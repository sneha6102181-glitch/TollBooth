// Package store is the Postgres system of record: teams, hashed API keys, usage ledger.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var ErrNotFound = errors.New("not found")

type Team struct {
	ID                 string
	Name               string
	MonthlyTokenBudget int64
	SoftLimitPct       int
	RPM                int
	Burst              int
	AllowedModels      []string
}

// SoftLimit is the token count at which warnings start.
func (t Team) SoftLimit() int64 { return t.MonthlyTokenBudget * int64(t.SoftLimitPct) / 100 }

// Allows reports whether the team may call the model (empty list = all models).
func (t Team) Allows(model string) bool {
	if len(t.AllowedModels) == 0 {
		return true
	}
	for _, m := range t.AllowedModels {
		if m == model {
			return true
		}
	}
	return false
}

type UsageRecord struct {
	TS               time.Time
	RequestID        string
	TeamID           string
	Model            string
	PromptTokens     int
	CompletionTokens int
	Cached           bool
	Status           int
	LatencyMS        int
}

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies embedded migrations in order. A session-level advisory lock
// serialises concurrent gateway replicas (and the seed Job) starting at once.
func (s *Store) Migrate(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	const lockID = 7_100_001 // arbitrary, constant per application
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return err
	}
	defer conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockID) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version int PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		base := strings.TrimPrefix(f, "migrations/")
		v, err := strconv.Atoi(strings.SplitN(base, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s: bad version prefix", f)
		}
		var done bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)", v).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, _ := migrationsFS.ReadFile(f)
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", f, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES ($1)", v); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Teams(ctx context.Context) ([]Team, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, monthly_token_budget, soft_limit_pct, rpm, burst, allowed_models FROM teams ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Team, error) {
		var t Team
		err := r.Scan(&t.ID, &t.Name, &t.MonthlyTokenBudget, &t.SoftLimitPct, &t.RPM, &t.Burst, &t.AllowedModels)
		return t, err
	})
}

// KeyTeam resolves a key hash to its team. Revoked keys are not found.
func (s *Store) KeyTeam(ctx context.Context, keyHash []byte) (string, error) {
	var team string
	err := s.pool.QueryRow(ctx, `SELECT team_id FROM api_keys WHERE key_hash=$1 AND revoked_at IS NULL`, keyHash).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return team, err
}

// MonthUsage sums billable (non-cached) tokens for a team since monthStart.
func (s *Store) MonthUsage(ctx context.Context, team string, monthStart time.Time) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(SUM(prompt_tokens + completion_tokens), 0)
		FROM usage_ledger WHERE team_id=$1 AND ts >= $2 AND NOT cached`, team, monthStart).Scan(&n)
	return n, err
}

// InsertUsage bulk-loads ledger rows with COPY (one round trip per batch).
func (s *Store) InsertUsage(ctx context.Context, recs []UsageRecord) error {
	_, err := s.pool.CopyFrom(ctx, pgx.Identifier{"usage_ledger"},
		[]string{"ts", "request_id", "team_id", "model", "prompt_tokens", "completion_tokens", "cached", "status", "latency_ms"},
		pgx.CopyFromSlice(len(recs), func(i int) ([]any, error) {
			r := recs[i]
			return []any{r.TS, r.RequestID, r.TeamID, r.Model, r.PromptTokens, r.CompletionTokens, r.Cached, r.Status, r.LatencyMS}, nil
		}))
	return err
}

// UpsertTeam creates or updates a team (used by `gateway seed`).
func (s *Store) UpsertTeam(ctx context.Context, t Team) error {
	if t.AllowedModels == nil {
		t.AllowedModels = []string{}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO teams (id, name, monthly_token_budget, soft_limit_pct, rpm, burst, allowed_models)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, monthly_token_budget=EXCLUDED.monthly_token_budget,
		  soft_limit_pct=EXCLUDED.soft_limit_pct, rpm=EXCLUDED.rpm, burst=EXCLUDED.burst,
		  allowed_models=EXCLUDED.allowed_models, updated_at=now()`,
		t.ID, t.Name, t.MonthlyTokenBudget, t.SoftLimitPct, t.RPM, t.Burst, t.AllowedModels)
	return err
}

// UpsertKey registers a key hash for a team (idempotent).
func (s *Store) UpsertKey(ctx context.Context, team string, keyHash []byte, prefix string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO api_keys (team_id, key_hash, key_prefix) VALUES ($1,$2,$3)
		ON CONFLICT (key_hash) DO UPDATE SET team_id=EXCLUDED.team_id, revoked_at=NULL`, team, keyHash, prefix)
	return err
}
