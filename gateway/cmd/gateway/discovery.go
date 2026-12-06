package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/balancer"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/config"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/meter"
)

// startDiscovery creates a balancer for every pool in POOL_SLOTS and keeps its
// replicas in sync with the pool Service's EndpointSlices. Pools not listed keep
// using their Service URL.
func startDiscovery(ctx context.Context, cfg config.Config, m *meter.Metrics) (map[string]*balancer.Pool, error) {
	if len(cfg.PoolSlots) == 0 {
		return nil, nil
	}
	pools := map[string]*balancer.Pool{}
	var targets []balancer.Target
	for _, up := range cfg.Upstreams {
		slots, ok := cfg.PoolSlots[up.Pool]
		if !ok || pools[up.Pool] != nil {
			continue
		}
		ns, svc, err := serviceOf(up.URL)
		if err != nil {
			return nil, fmt.Errorf("pool %s: %w", up.Pool, err)
		}
		p := balancer.New(up.Pool, slots)
		pool := up.Pool
		m.PoolEndpoints.WithLabelValues(pool).Set(0)
		m.GatewayQueued.WithLabelValues(pool).Set(0)
		m.DiscoveryErrors.WithLabelValues(pool).Add(0)
		p.OnChange = func(ready, queued int) {
			m.PoolEndpoints.WithLabelValues(pool).Set(float64(ready))
			m.GatewayQueued.WithLabelValues(pool).Set(float64(queued))
		}
		pools[up.Pool] = p
		targets = append(targets, balancer.Target{Pool: p, Namespace: ns, Service: svc, PortName: "http"})
	}
	src, err := balancer.InCluster(targets, time.Second)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	lastLog := map[string]time.Time{}
	src.OnError = func(t balancer.Target, err error) {
		m.DiscoveryErrors.WithLabelValues(t.Pool.Name).Inc()
		mu.Lock()
		defer mu.Unlock()
		if time.Since(lastLog[t.Pool.Name]) > 30*time.Second { // one line per pool per 30 s, not per second
			lastLog[t.Pool.Name] = time.Now()
			slog.Warn("endpoint discovery failed; keeping last known replicas", "pool", t.Pool.Name, "err", err)
		}
	}
	go src.Run(ctx)
	for name := range pools {
		slog.Info("gateway-side balancing enabled", "pool", name, "slots_per_replica", cfg.PoolSlots[name])
	}
	return pools, nil
}

// serviceOf turns http://<svc>.<ns>.svc[.cluster.local]:port into (ns, svc).
func serviceOf(raw string) (string, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", err
	}
	parts := strings.Split(u.Hostname(), ".")
	if len(parts) < 3 || parts[2] != "svc" {
		return "", "", fmt.Errorf("upstream %q is not a <service>.<namespace>.svc URL; can't discover its endpoints", raw)
	}
	return parts[1], parts[0], nil
}
