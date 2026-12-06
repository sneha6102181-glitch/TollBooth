package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

// Integration test against a real Postgres. Run with:
//
//	TEST_DATABASE_URL=postgres://... go test ./internal/store/
func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.pool.Exec(ctx, `DROP TABLE IF EXISTS usage_ledger, api_keys, teams, schema_migrations CASCADE`); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMigrateConcurrentAndIdempotent(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 { // four "replicas" starting at once must not race
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.Migrate(ctx) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}
	var n int
	_ = s.pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&n)
	if n != 1 {
		t.Fatalf("want 1 applied migration, got %d", n)
	}
}

func TestTeamsKeysAndUsage(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	team := Team{ID: "search", Name: "Search", MonthlyTokenBudget: 1000, SoftLimitPct: 80, RPM: 60, Burst: 5}
	if err := s.UpsertTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	team.MonthlyTokenBudget = 2000 // upsert updates in place
	if err := s.UpsertTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	teams, err := s.Teams(ctx)
	if err != nil || len(teams) != 1 || teams[0].MonthlyTokenBudget != 2000 || teams[0].SoftLimit() != 1600 {
		t.Fatalf("teams = %+v, err=%v", teams, err)
	}

	h := sha256.Sum256([]byte("tb_search_secret"))
	if err := s.UpsertKey(ctx, "search", h[:], "tb_search"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.KeyTeam(ctx, h[:]); err != nil || got != "search" {
		t.Fatalf("KeyTeam = %q, %v", got, err)
	}
	bad := sha256.Sum256([]byte("nope"))
	if _, err := s.KeyTeam(ctx, bad[:]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown key: want ErrNotFound, got %v", err)
	}

	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	recs := []UsageRecord{
		{TS: now, RequestID: "a", TeamID: "search", Model: "m", PromptTokens: 10, CompletionTokens: 20, Status: 200, LatencyMS: 5},
		{TS: now, RequestID: "b", TeamID: "search", Model: "m", PromptTokens: 100, CompletionTokens: 100, Cached: true, Status: 200},
		{TS: monthStart.Add(-time.Hour), RequestID: "c", TeamID: "search", Model: "m", PromptTokens: 500, Status: 200},
	}
	if err := s.InsertUsage(ctx, recs); err != nil {
		t.Fatal(err)
	}
	// cached rows are free and last month's rows don't count
	if n, err := s.MonthUsage(ctx, "search", monthStart); err != nil || n != 30 {
		t.Fatalf("MonthUsage = %d, %v; want 30", n, err)
	}
}
