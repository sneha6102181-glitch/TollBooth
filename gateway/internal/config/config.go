// Package config loads gateway settings from environment variables (12-factor).
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Upstream is one model served by one llama.cpp pool.
type Upstream struct {
	Model string // OpenAI "model" name clients send
	Pool  string // pool label used in metrics and autoscaling (chat, batch)
	URL   string // base URL of the OpenAI-compatible server
}

type Config struct {
	ListenAddr      string
	MetricsAddr     string
	DatabaseURL     string
	RedisAddr       string
	RedisPassword   string
	Upstreams       map[string]Upstream
	DefaultMaxTok   int            // injected when the client sends no max_tokens
	MaxTokCap       int            // hard ceiling per request
	CacheEnabled    bool           // exact-match response cache
	CacheTTL        time.Duration  //
	FailOpen        bool           // if Valkey is down: true = serve unmetered, false = 503
	UpstreamTimeout time.Duration  // includes scale-from-zero cold start for batch pools
	PoolSlots       map[string]int // pool -> llama.cpp slots per replica; set = gateway balances that pool (ADR-0003)
	TeamRefresh     time.Duration  // how often team budgets/limits are reloaded from Postgres
	MaxBodyBytes    int64
	LogLevel        string
}

func Load() (Config, error) {
	c := Config{
		ListenAddr:      env("LISTEN_ADDR", ":8080"),
		MetricsAddr:     env("METRICS_ADDR", ":9090"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		RedisAddr:       env("REDIS_ADDR", "valkey.data.svc:6379"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
		DefaultMaxTok:   envInt("DEFAULT_MAX_TOKENS", 256),
		MaxTokCap:       envInt("MAX_TOKENS_CAP", 2048),
		CacheEnabled:    envBool("CACHE_ENABLED", true),
		CacheTTL:        envDur("CACHE_TTL", time.Hour),
		FailOpen:        envBool("FAIL_OPEN", false),
		UpstreamTimeout: envDur("UPSTREAM_TIMEOUT", 180*time.Second),
		TeamRefresh:     envDur("TEAM_REFRESH", 15*time.Second),
		MaxBodyBytes:    int64(envInt("MAX_BODY_BYTES", 1<<20)),
		LogLevel:        env("LOG_LEVEL", "info"),
	}
	if c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is required")
	}
	ups, err := ParseUpstreams(os.Getenv("UPSTREAMS"))
	if err != nil {
		return c, err
	}
	c.Upstreams = ups
	if c.PoolSlots, err = ParsePoolSlots(os.Getenv("POOL_SLOTS")); err != nil {
		return c, err
	}
	if c.DefaultMaxTok > c.MaxTokCap {
		return c, fmt.Errorf("DEFAULT_MAX_TOKENS (%d) > MAX_TOKENS_CAP (%d)", c.DefaultMaxTok, c.MaxTokCap)
	}
	return c, nil
}

// ParseUpstreams parses "model|pool|url,model|pool|url".
func ParseUpstreams(s string) (map[string]Upstream, error) {
	out := map[string]Upstream{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		p := strings.Split(item, "|")
		if len(p) != 3 || p[0] == "" || p[1] == "" || !strings.HasPrefix(p[2], "http") {
			return nil, fmt.Errorf("bad UPSTREAMS entry %q (want model|pool|http://host:port)", item)
		}
		out[p[0]] = Upstream{Model: p[0], Pool: p[1], URL: strings.TrimRight(p[2], "/")}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("UPSTREAMS is empty")
	}
	return out, nil
}

// ParsePoolSlots parses "chat=2,batch=1".
func ParsePoolSlots(s string) (map[string]int, error) {
	out := map[string]int{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		n, err := strconv.Atoi(v)
		if !ok || k == "" || err != nil || n < 1 {
			return nil, fmt.Errorf("bad POOL_SLOTS entry %q (want pool=slots, slots >= 1)", item)
		}
		out[k] = n
	}
	return out, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil {
		return v
	}
	return def
}
