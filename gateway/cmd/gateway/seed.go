package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/auth"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

type teamsFile struct {
	Teams []struct {
		ID                 string   `yaml:"id"`
		Name               string   `yaml:"name"`
		MonthlyTokenBudget int64    `yaml:"monthly_token_budget"`
		SoftLimitPct       int      `yaml:"soft_limit_pct"`
		RPM                int      `yaml:"rpm"`
		Burst              int      `yaml:"burst"`
		AllowedModels      []string `yaml:"allowed_models"`
	} `yaml:"teams"`
}

// runSeed upserts teams from YAML and API keys from a "team=key" file.
// Idempotent: safe to run on every deploy. Only key hashes reach Postgres.
func runSeed(args []string) int {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	teamsPath := fs.String("teams", "/config/teams.yaml", "teams YAML")
	keysPath := fs.String("keys", "/secrets/api-keys.env", "team=key lines")
	_ = fs.Parse(args)
	setupLogging("info")
	if err := seed(*teamsPath, *keysPath); err != nil {
		slog.Error("seed failed", "err", err)
		return 1
	}
	return 0
}

func seed(teamsPath, keysPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	raw, err := os.ReadFile(teamsPath)
	if err != nil {
		return err
	}
	var tf teamsFile
	if err := yaml.Unmarshal(raw, &tf); err != nil {
		return fmt.Errorf("%s: %w", teamsPath, err)
	}
	st, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := retry(ctx, "postgres migrate", time.Minute, st.Migrate); err != nil {
		return err
	}
	known := map[string]bool{}
	for _, t := range tf.Teams {
		if err := st.UpsertTeam(ctx, store.Team{ID: t.ID, Name: t.Name, MonthlyTokenBudget: t.MonthlyTokenBudget,
			SoftLimitPct: t.SoftLimitPct, RPM: t.RPM, Burst: t.Burst, AllowedModels: t.AllowedModels}); err != nil {
			return fmt.Errorf("team %s: %w", t.ID, err)
		}
		known[t.ID] = true
		slog.Info("team upserted", "team", t.ID, "budget", t.MonthlyTokenBudget, "rpm", t.RPM)
	}
	f, err := os.Open(keysPath)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		team, key, ok := strings.Cut(line, "=")
		if !ok || !known[team] || len(key) < 24 {
			return fmt.Errorf("bad key line for team %q (unknown team or key too short)", team)
		}
		h := auth.HashKey(key)
		if err := st.UpsertKey(ctx, team, h[:], key[:12]); err != nil {
			return err
		}
		n++
	}
	slog.Info("seed complete", "teams", len(tf.Teams), "keys", n)
	return sc.Err()
}
