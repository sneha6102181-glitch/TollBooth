// Command gateway is Tollbooth's OpenAI-compatible LLM gateway.
//
//	gateway                         serve (config from env)
//	gateway seed --teams F --keys F  upsert teams and API keys, then exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/auth"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/cache"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/config"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/ledger"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/limits"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/meter"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/proxy"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/teams"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/telemetry"
)

var version = "dev" // set with -ldflags "-X main.version=..."

func main() {
	if len(os.Args) > 1 && os.Args[1] == "seed" {
		os.Exit(runSeed(os.Args[2:]))
	}
	if err := run(); err != nil {
		slog.Error("gateway exited", "err", err)
		os.Exit(1)
	}
}

func setupLogging(level string) {
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(level))
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})))
}

// retry keeps trying fn until it succeeds or the deadline passes, so the
// gateway tolerates starting before Postgres is ready (no init-container needed).
func retry(ctx context.Context, what string, d time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for wait := 500 * time.Millisecond; ; wait = min(wait*2, 5*time.Second) {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		slog.Warn("waiting for dependency", "what", what, "err", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, err)
		case <-time.After(wait):
		}
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	setupLogging(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.Setup(ctx, "tollbooth-gateway", version)
	if err != nil {
		return err
	}
	defer shutdownTracing(context.Background()) //nolint:errcheck

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := retry(ctx, "postgres migrate", 2*time.Minute, st.Migrate); err != nil {
		return err
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword,
		DialTimeout: 2 * time.Second, ReadTimeout: 500 * time.Millisecond, WriteTimeout: 500 * time.Millisecond})
	defer rdb.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := meter.New(reg)
	for _, u := range cfg.Upstreams {
		m.ModelInfo.WithLabelValues(u.Model, u.Pool).Set(1)
		m.Inflight.WithLabelValues(u.Pool, u.Model).Set(0) // series exists before the first request: KEDA reads 0, not "no data"
	}

	registry := teams.NewRegistry(st, func(ts []store.Team) {
		for _, t := range ts {
			m.InitTeam(t.ID)
			m.BudgetLimit.WithLabelValues(t.ID, "hard").Set(float64(t.MonthlyTokenBudget))
			m.BudgetLimit.WithLabelValues(t.ID, "soft").Set(float64(t.SoftLimit()))
		}
	})
	if err := retry(ctx, "load teams", time.Minute, registry.Refresh); err != nil {
		return err
	}
	go registry.Run(ctx, cfg.TeamRefresh)

	lw := ledger.NewWriter(st, m.LedgerDropped)
	ledgerCtx, stopLedger := context.WithCancel(context.Background())
	defer stopLedger()
	go lw.Run(ledgerCtx)

	var c *cache.Cache
	if cfg.CacheEnabled {
		c = cache.New(rdb, cfg.CacheTTL)
	}
	// No keep-alive to the model pools. Through a Service, kube-proxy picks a backend per
	// connection, so pooled connections pinned traffic to the pods that existed when they
	// were opened (measured: ADR-0003). Balanced pools dial replicas directly, where it
	// doesn't matter. A request lasts seconds; an in-cluster TCP handshake < 1 ms.
	client := &http.Client{Transport: otelhttp.NewTransport(&http.Transport{
		DisableKeepAlives: true, ResponseHeaderTimeout: cfg.UpstreamTimeout,
	})}
	ready := func(ctx context.Context) error {
		if err := st.Ping(ctx); err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		if err := rdb.Ping(ctx).Err(); err != nil && !cfg.FailOpen {
			return fmt.Errorf("valkey: %w", err)
		}
		return nil
	}
	h := proxy.New(cfg, auth.New(st, time.Minute), registry, limits.New(rdb, st), c, lw, m, client, ready)
	if pools, err := startDiscovery(ctx, cfg, m); err != nil {
		slog.Warn("gateway-side balancing disabled; using pool Services", "err", err)
	} else if pools != nil {
		h.SetBalancers(pools)
	}

	api := &http.Server{Addr: cfg.ListenAddr, Handler: otelhttp.NewHandler(h.Routes(), "gateway",
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" && r.URL.Path != "/readyz" })),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second} // no WriteTimeout: streams are long
	metricsSrv := &http.Server{Addr: cfg.MetricsAddr, Handler: promhttp.HandlerFor(reg, promhttp.HandlerOpts{}),
		ReadHeaderTimeout: 5 * time.Second}

	errc := make(chan error, 2)
	go func() { errc <- api.ListenAndServe() }()
	go func() { errc <- metricsSrv.ListenAndServe() }()
	slog.Info("gateway started", "version", version, "listen", cfg.ListenAddr, "metrics", cfg.MetricsAddr,
		"models", len(cfg.Upstreams), "cache", cfg.CacheEnabled, "fail_open", cfg.FailOpen)

	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	// Graceful shutdown: stop accepting, let in-flight requests (and their
	// budget settlements) finish, then flush the ledger.
	slog.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = api.Shutdown(sctx)
	_ = metricsSrv.Shutdown(sctx)
	stopLedger()
	select {
	case <-lw.Done():
	case <-sctx.Done():
	}
	return nil
}
