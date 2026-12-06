// Package meter defines the gateway's Prometheus metrics. Every series that
// feeds cost attribution carries a `team` label; team cardinality is bounded
// (teams come from Postgres, unauthenticated traffic is labelled "unknown").
package meter

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type Metrics struct {
	Requests         *prometheus.CounterVec
	Tokens           *prometheus.CounterVec
	CacheSavedTokens *prometheus.CounterVec
	Rejections       *prometheus.CounterVec
	Duration         *prometheus.HistogramVec
	TTFT             *prometheus.HistogramVec
	Inflight         *prometheus.GaugeVec
	UpstreamWait     *prometheus.HistogramVec
	PoolEndpoints    *prometheus.GaugeVec
	GatewayQueued    *prometheus.GaugeVec
	DiscoveryErrors  *prometheus.CounterVec
	BudgetUsed       *prometheus.GaugeVec
	BudgetLimit      *prometheus.GaugeVec
	ModelInfo        *prometheus.GaugeVec
	LedgerDropped    prometheus.Counter
	LimiterErrors    prometheus.Counter
}

// LLM latencies span 50 ms (cache hit) to minutes (long generation / cold start).
var latencyBuckets = []float64{.05, .1, .25, .5, 1, 2, 4, 8, 16, 32, 64, 128}

func New(reg prometheus.Registerer) *Metrics {
	f := promauto.With(reg)
	return &Metrics{
		Requests: f.NewCounterVec(prometheus.CounterOpts{Name: "tollbooth_requests_total",
			Help: "Chat completion requests by outcome."}, []string{"team", "model", "code", "cache"}),
		Tokens: f.NewCounterVec(prometheus.CounterOpts{Name: "tollbooth_tokens_total",
			Help: "Billable tokens processed by the model (cache hits excluded)."}, []string{"team", "model", "kind"}),
		CacheSavedTokens: f.NewCounterVec(prometheus.CounterOpts{Name: "tollbooth_cache_saved_tokens_total",
			Help: "Tokens served from cache instead of the model."}, []string{"team", "model"}),
		Rejections: f.NewCounterVec(prometheus.CounterOpts{Name: "tollbooth_rejections_total",
			Help: "Requests refused by the gateway, by reason."}, []string{"team", "reason"}),
		Duration: f.NewHistogramVec(prometheus.HistogramOpts{Name: "tollbooth_request_duration_seconds",
			Help: "End-to-end request latency at the gateway.", Buckets: latencyBuckets}, []string{"team", "model", "cache"}),
		TTFT: f.NewHistogramVec(prometheus.HistogramOpts{Name: "tollbooth_time_to_first_token_seconds",
			Help: "Time to first streamed content token.", Buckets: latencyBuckets}, []string{"model"}),
		Inflight: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_upstream_inflight_requests",
			Help: "Requests currently waiting on or being served by a model pool (autoscaling signal)."}, []string{"pool", "model"}),
		UpstreamWait: f.NewHistogramVec(prometheus.HistogramOpts{Name: "tollbooth_upstream_wait_seconds",
			Help:    "Time requests waited before being sent to a pool: gateway queue (all slots busy), scale from zero, rollouts. Only waits > 0 are observed.",
			Buckets: []float64{0.5, 1, 2, 5, 10, 15, 20, 30, 45, 60, 90, 120, 180}}, []string{"pool"}),
		PoolEndpoints: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_pool_endpoints",
			Help: "Ready replicas of a pool as seen by this gateway's endpoint discovery."}, []string{"pool"}),
		GatewayQueued: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_gateway_queued_requests",
			Help: "Requests held in this gateway waiting for a free slot on a pool replica."}, []string{"pool"}),
		DiscoveryErrors: f.NewCounterVec(prometheus.CounterOpts{Name: "tollbooth_endpoint_discovery_errors_total",
			Help: "Failed EndpointSlice polls (last known endpoints are kept)."}, []string{"pool"}),
		BudgetUsed: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_budget_used_tokens",
			Help: "Tokens committed against the team's monthly budget (as last seen by this replica)."}, []string{"team"}),
		BudgetLimit: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_budget_limit_tokens",
			Help: "Monthly token budget limits."}, []string{"team", "kind"}),
		ModelInfo: f.NewGaugeVec(prometheus.GaugeOpts{Name: "tollbooth_model_info",
			Help: "Static model -> pool mapping (value 1), for joining token metrics to pool costs."}, []string{"model", "pool"}),
		LedgerDropped: f.NewCounter(prometheus.CounterOpts{Name: "tollbooth_ledger_dropped_total",
			Help: "Usage records dropped because the ledger buffer was full or Postgres failed."}),
		LimiterErrors: f.NewCounter(prometheus.CounterOpts{Name: "tollbooth_limiter_errors_total",
			Help: "Valkey errors in rate limiting / budgeting."}),
	}
}

// Rejection reasons a known team can hit. Kept in one place so counters can be
// pre-initialised (see InitTeam).
var TeamRejectionReasons = []string{"budget_exceeded", "rate_limit_exceeded", "model_not_allowed",
	"invalid_request", "body_too_large", "model_not_found"}

// InitTeam creates the team's counter series at 0. Without this, a counter's first
// sample is already 1, so increase()/rate() see no change and alerts such as
// TollboothBudgetExhausted never fire on the first refusals (found in make demo-budget).
func (m *Metrics) InitTeam(team string) {
	for _, r := range TeamRejectionReasons {
		m.Rejections.WithLabelValues(team, r).Add(0)
	}
}
