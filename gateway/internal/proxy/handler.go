// Package proxy is the OpenAI-compatible front door: authenticate, authorise,
// rate-limit, reserve budget, serve from cache or forward to the model pool,
// then meter and settle.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/auth"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/balancer"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/cache"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/config"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/limits"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/meter"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/openai"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

type Authenticator interface {
	Team(ctx context.Context, key string) (string, error)
}

type TeamLookup interface {
	Get(id string) (store.Team, bool)
}

type Limiter interface {
	Allow(ctx context.Context, team string, rpm, burst int) (limits.RateResult, error)
	Reserve(ctx context.Context, team string, n, hard int64) (limits.Reservation, error)
	Settle(ctx context.Context, r limits.Reservation, actual int64) (int64, error)
}

type Recorder interface{ Record(store.UsageRecord) }

type Handler struct {
	cfg    config.Config
	auth   Authenticator
	teams  TeamLookup
	lim    Limiter
	cache  *cache.Cache // nil = disabled
	ledger Recorder
	m      *meter.Metrics
	client *http.Client
	pools  map[string]*balancer.Pool // pool name -> gateway-side balancer; absent = use the Service URL
	ready  func(ctx context.Context) error
	now    func() time.Time
}

func New(cfg config.Config, a Authenticator, t TeamLookup, l Limiter, c *cache.Cache, rec Recorder,
	m *meter.Metrics, client *http.Client, ready func(context.Context) error) *Handler {
	return &Handler{cfg: cfg, auth: a, teams: t, lim: l, cache: c, ledger: rec, m: m,
		client: client, ready: ready, now: time.Now}
}

var tracer = otel.Tracer("tollbooth/gateway")

func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", h.chat)
	mux.HandleFunc("GET /v1/models", h.models)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.ready(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// call carries per-request state for logging/metering.
type call struct {
	id       string
	start    time.Time
	team     string
	model    string
	pool     string
	cache    string // HIT, MISS, BYPASS
	status   int
	usage    openai.Usage
	ttft     time.Duration
	wait     time.Duration // time spent waiting for the pool to accept the request (scale from zero)
	upstream bool
}

// SetBalancers makes the handler dispatch to pool replicas itself (ADR-0003).
func (h *Handler) SetBalancers(pools map[string]*balancer.Pool) { h.pools = pools }

func writeErr(w http.ResponseWriter, status int, typ, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(openai.ErrorBody(typ, code, msg))
}

func (h *Handler) reject(w http.ResponseWriter, c *call, status int, typ, reason, msg string) {
	c.status = status
	team := c.team
	if team == "" {
		team = "unknown"
	}
	h.m.Rejections.WithLabelValues(team, reason).Inc()
	writeErr(w, status, typ, reason, msg)
	slog.Info("request rejected", "request_id", c.id, "team", team, "model", c.model, "status", status, "reason", reason)
}

func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request, c *call) (store.Team, bool) {
	ctx, span := tracer.Start(r.Context(), "auth")
	defer span.End()
	key, err := auth.BearerKey(r)
	if err != nil {
		h.reject(w, c, http.StatusUnauthorized, "authentication_error", "missing_api_key", err.Error())
		return store.Team{}, false
	}
	teamID, err := h.auth.Team(ctx, key)
	if errors.Is(err, auth.ErrInvalidKey) {
		h.reject(w, c, http.StatusUnauthorized, "authentication_error", "invalid_api_key", err.Error())
		return store.Team{}, false
	}
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		h.reject(w, c, http.StatusServiceUnavailable, "api_error", "auth_unavailable", "authentication backend unavailable")
		return store.Team{}, false
	}
	c.team = teamID
	span.SetAttributes(attribute.String("tollbooth.team", teamID))
	t, ok := h.teams.Get(teamID)
	if !ok {
		h.reject(w, c, http.StatusForbidden, "permission_error", "team_not_configured", "team has no limits configured yet")
		return store.Team{}, false
	}
	return t, true
}

func (h *Handler) chat(w http.ResponseWriter, r *http.Request) {
	c := &call{id: requestID(r), start: h.now(), cache: "BYPASS"}
	w.Header().Set("X-Request-Id", c.id)
	span := trace.SpanFromContext(r.Context())
	defer h.finish(r.Context(), c)

	team, ok := h.authenticate(w, r, c)
	if !ok {
		return
	}
	w.Header().Set("X-Tollbooth-Team", team.ID)

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if err != nil {
		h.reject(w, c, http.StatusRequestEntityTooLarge, "invalid_request_error", "body_too_large",
			fmt.Sprintf("request body exceeds %d bytes", h.cfg.MaxBodyBytes))
		return
	}
	req, err := openai.ParseChat(body, h.cfg.DefaultMaxTok, h.cfg.MaxTokCap)
	if err != nil {
		h.reject(w, c, http.StatusBadRequest, "invalid_request_error", "invalid_request", err.Error())
		return
	}
	c.model = req.Model
	up, ok := h.cfg.Upstreams[req.Model]
	if !ok {
		c.model = "unknown" // never use client input as a metric label
		h.reject(w, c, http.StatusNotFound, "invalid_request_error", "model_not_found",
			fmt.Sprintf("model %q is not served by this gateway", req.Model))
		return
	}
	c.pool = up.Pool
	span.SetAttributes(attribute.String("tollbooth.team", team.ID), attribute.String("tollbooth.model", req.Model))
	if !team.Allows(req.Model) {
		h.reject(w, c, http.StatusForbidden, "permission_error", "model_not_allowed",
			fmt.Sprintf("team %q may not use model %q", team.ID, req.Model))
		return
	}

	// --- rate limit
	if !h.rateLimit(w, r.Context(), c, team) {
		return
	}

	// --- budget: reserve worst case (prompt estimate + max_tokens), settle later
	want := int64(req.EstimatePromptTokens() + req.MaxTokens)
	res, ok := h.reserve(w, r.Context(), c, team, want)
	if !ok {
		return
	}
	var actual int64
	defer func() {
		if res == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		used, err := h.lim.Settle(ctx, *res, actual)
		if err != nil {
			h.m.LimiterErrors.Inc()
			slog.Error("budget settle failed", "request_id", c.id, "team", team.ID, "err", err)
			return
		}
		h.m.BudgetUsed.WithLabelValues(team.ID).Set(float64(used))
	}()

	// --- cache
	var cacheKey string
	if h.cache != nil && req.Cacheable() {
		cacheKey, _ = req.CacheKey(team.ID)
		if h.serveFromCache(w, r.Context(), c, cacheKey) {
			return // actual stays 0: cache hits are free for the team
		}
		c.cache = "MISS"
	}

	// --- upstream
	actual = h.forward(w, r.Context(), c, up, req, cacheKey)
}

func (h *Handler) rateLimit(w http.ResponseWriter, ctx context.Context, c *call, team store.Team) bool {
	ctx, span := tracer.Start(ctx, "ratelimit")
	defer span.End()
	rr, err := h.lim.Allow(ctx, team.ID, team.RPM, team.Burst)
	if err != nil {
		h.m.LimiterErrors.Inc()
		if h.cfg.FailOpen {
			slog.Warn("rate limiter unavailable, failing open", "err", err)
			return true
		}
		h.reject(w, c, http.StatusServiceUnavailable, "api_error", "limiter_unavailable", "rate limiter unavailable")
		return false
	}
	if !rr.Allowed {
		secs := int(math.Ceil(rr.RetryAfter.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
		h.reject(w, c, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded",
			fmt.Sprintf("team %q exceeded %d requests/minute (burst %d); retry after %ds", team.ID, team.RPM, team.Burst, max(secs, 1)))
		return false
	}
	return true
}

func (h *Handler) reserve(w http.ResponseWriter, ctx context.Context, c *call, team store.Team, want int64) (*limits.Reservation, bool) {
	ctx, span := tracer.Start(ctx, "budget.reserve")
	defer span.End()
	hard := team.MonthlyTokenBudget
	res, err := h.lim.Reserve(ctx, team.ID, want, hard)
	if err != nil {
		h.m.LimiterErrors.Inc()
		if h.cfg.FailOpen {
			slog.Warn("budget store unavailable, failing open (unmetered)", "err", err)
			return nil, true
		}
		h.reject(w, c, http.StatusServiceUnavailable, "api_error", "budget_unavailable", "budget service unavailable")
		return nil, false
	}
	w.Header().Set("X-Tollbooth-Budget-Limit", strconv.FormatInt(hard, 10))
	w.Header().Set("X-Tollbooth-Budget-Committed", strconv.FormatInt(res.Used, 10))
	h.m.BudgetUsed.WithLabelValues(team.ID).Set(float64(res.Used))
	if !res.Allowed {
		msg := fmt.Sprintf("team %q has used its monthly token budget (%d of %d tokens). Ask the platform team to raise it, or wait for the next month.",
			team.ID, res.Used, hard)
		if res.Used < hard {
			msg = fmt.Sprintf("this request may need up to %d tokens (prompt estimate + max_tokens) but team %q has only %d of its %d monthly tokens left; lower max_tokens",
				want, team.ID, hard-res.Used, hard)
		}
		h.reject(w, c, http.StatusTooManyRequests, "insufficient_quota", "budget_exceeded", msg)
		return nil, false
	}
	if res.Used >= team.SoftLimit() {
		pct := float64(res.Used) / float64(max(hard, 1)) * 100
		w.Header().Set("X-Tollbooth-Budget-Warning",
			fmt.Sprintf("team %s has committed %.0f%% of its monthly token budget (soft limit %d%%)", team.ID, pct, team.SoftLimitPct))
	}
	return &res, true
}

func (h *Handler) serveFromCache(w http.ResponseWriter, ctx context.Context, c *call, key string) bool {
	ctx, span := tracer.Start(ctx, "cache.lookup")
	defer span.End()
	e, err := h.cache.Get(ctx, key)
	if err != nil {
		slog.Warn("cache get failed", "err", err) // cache is an optimisation: degrade to MISS
		return false
	}
	span.SetAttributes(attribute.Bool("tollbooth.cache_hit", e != nil))
	if e == nil {
		return false
	}
	c.cache, c.status = "HIT", http.StatusOK
	c.usage = openai.Usage{PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens}
	h.m.CacheSavedTokens.WithLabelValues(c.team, c.model).Add(float64(c.usage.Total()))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Tollbooth-Cache", "HIT")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(e.Body)
	return true
}

// forward proxies to the pool and returns the billable tokens actually used.
func (h *Handler) forward(w http.ResponseWriter, ctx context.Context, c *call, up config.Upstream, req *openai.ChatRequest, cacheKey string) int64 {
	c.upstream = true
	ctx, cancel := context.WithTimeout(ctx, h.cfg.UpstreamTimeout)
	defer cancel()
	inflight := h.m.Inflight.WithLabelValues(up.Pool, up.Model)
	inflight.Inc()
	defer inflight.Dec()

	resp, release, err := h.send(ctx, c, up, req.Body())
	defer release() // after the body (incl. a stream) has been relayed: the replica's slot is busy until then
	if c.wait > 0 {
		w.Header().Set("X-Tollbooth-Upstream-Wait", c.wait.Round(time.Millisecond).String())
	}
	if err != nil {
		status, code := http.StatusBadGateway, "upstream_unavailable"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status, code = http.StatusGatewayTimeout, "upstream_timeout"
		}
		c.status = status
		writeErr(w, status, "api_error", code, fmt.Sprintf("model pool %q: %v", up.Pool, err))
		return 0
	}
	defer resp.Body.Close()
	w.Header().Set("X-Tollbooth-Cache", c.cache)

	if resp.StatusCode != http.StatusOK {
		// pass the model server's (OpenAI-shaped) error through, not billable
		c.status = resp.StatusCode
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
		return 0
	}
	if req.Stream {
		h.stream(w, c, resp.Body, req.ClientWantsUsage)
	} else {
		h.unary(w, ctx, c, resp.Body, cacheKey)
	}
	return int64(c.usage.Total())
}

// send posts the request to the pool and returns the response plus a release func
// that frees the replica's slot (always non-nil; call it when the response is done).
//
// With a balancer the gateway picks the replica and queues when every slot is busy
// or the pool has no ready replica (scale from zero). Without one it posts to the
// Service; a pool with no ready endpoints then refuses connections, and we retry.
// Either way the request counts as in-flight while it waits, which is the signal
// KEDA scales on. Only failures that guarantee the model server did not process
// the request are retried: a failed dial (nothing was sent) and 503 (llama.cpp
// still loading the model). Errors after the request was sent are returned as is:
// a POST is not idempotent and tokens may already have been generated.
func (h *Handler) send(ctx context.Context, c *call, up config.Upstream, body []byte) (*http.Response, func(), error) {
	start, backoff := time.Now(), 250*time.Millisecond
	noop := func() {}
	defer func() {
		if c.wait > 0 {
			h.m.UpstreamWait.WithLabelValues(up.Pool).Observe(c.wait.Seconds())
		}
	}()
	pool := h.pools[up.Pool]
	for {
		target, release := up.URL, noop
		if pool != nil && pool.Synced() {
			addr, rel, err := pool.Acquire(ctx)
			if err != nil {
				c.wait = time.Since(start)
				return nil, noop, fmt.Errorf("no free replica in pool %q after %s: %w", up.Pool, c.wait.Round(time.Second), err)
			}
			target, release = "http://"+addr, rel
		}
		if w := time.Since(start); w >= time.Millisecond {
			c.wait = w
		}
		// A fresh request: the client's Authorization header (its team API key)
		// is never forwarded to the model server.
		ureq, _ := http.NewRequestWithContext(ctx, http.MethodPost, target+"/v1/chat/completions", bytes.NewReader(body))
		ureq.Header.Set("Content-Type", "application/json")
		ureq.Header.Set("X-Request-Id", c.id)
		resp, err := h.client.Do(ureq)
		if !notReady(resp, err) {
			return resp, release, err
		}
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		release()
		select {
		case <-ctx.Done():
			c.wait = time.Since(start)
			if err == nil {
				err = fmt.Errorf("pool not ready after %s: %w", c.wait.Round(time.Second), ctx.Err())
			}
			return nil, noop, err
		case <-time.After(backoff):
		}
		c.wait = time.Since(start)
		backoff = min(backoff*2, 2*time.Second)
	}
}

// notReady reports whether the pool could not take the request yet, in a way
// that guarantees the request was not processed.
func notReady(resp *http.Response, err error) bool {
	if err != nil {
		var op *net.OpError
		return errors.As(err, &op) && op.Op == "dial"
	}
	return resp.StatusCode == http.StatusServiceUnavailable
}

func (h *Handler) unary(w http.ResponseWriter, ctx context.Context, c *call, body io.Reader, cacheKey string) {
	b, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		c.status = http.StatusBadGateway
		writeErr(w, http.StatusBadGateway, "api_error", "upstream_read_failed", err.Error())
		return
	}
	var parsed struct {
		Usage openai.Usage `json:"usage"`
	}
	_ = json.Unmarshal(b, &parsed)
	c.usage, c.status = parsed.Usage, http.StatusOK
	if cacheKey != "" && parsed.Usage.CompletionTokens > 0 {
		if err := h.cache.Set(ctx, cacheKey, cache.Entry{Body: b, PromptTokens: c.usage.PromptTokens,
			CompletionTokens: c.usage.CompletionTokens}); err != nil {
			slog.Warn("cache set failed", "err", err)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// stream relays SSE events as they arrive, measuring time-to-first-token and
// reading the final usage chunk. If the client did not ask for usage, that
// chunk is withheld (its empty `choices` array breaks naive clients).
func (h *Handler) stream(w http.ResponseWriter, c *call, body io.Reader, clientWantsUsage bool) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	c.status = http.StatusOK

	br := bufio.NewReaderSize(body, 64<<10)
	contentChunks := 0
	gotUsage := false
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			forward := true
			if data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data: ")); ok && !bytes.Equal(data, []byte("[DONE]")) {
				var chunk struct {
					Choices []struct {
						Delta struct {
							Content *string `json:"content"`
						} `json:"delta"`
					} `json:"choices"`
					Usage *openai.Usage `json:"usage"`
				}
				if json.Unmarshal(data, &chunk) == nil {
					if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != nil && *chunk.Choices[0].Delta.Content != "" {
						if contentChunks == 0 {
							c.ttft = h.now().Sub(c.start)
						}
						contentChunks++
					}
					if chunk.Usage != nil {
						c.usage, gotUsage = *chunk.Usage, true
						forward = clientWantsUsage
					}
				}
			}
			if forward {
				if _, werr := w.Write(line); werr != nil {
					break // client went away; ctx cancellation stops the upstream
				}
			}
			if len(bytes.TrimSpace(line)) == 0 {
				_ = rc.Flush()
			}
		}
		if err != nil {
			break
		}
	}
	if !gotUsage {
		// interrupted stream: bill what we observed (~1 token per content chunk)
		c.usage.CompletionTokens = contentChunks
	}
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	c := &call{id: requestID(r), start: h.now()}
	team, ok := h.authenticate(w, r, c)
	if !ok {
		return
	}
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: []model{}}
	for id := range h.cfg.Upstreams {
		if team.Allows(id) {
			out.Data = append(out.Data, model{ID: id, Object: "model", OwnedBy: "tollbooth"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// finish records metrics, the ledger row and one structured log line.
func (h *Handler) finish(ctx context.Context, c *call) {
	if c.team == "" || c.model == "" || c.model == "unknown" || c.status == 0 {
		return // rejected before a valid team+model was known: counted in Rejections
	}
	elapsed := h.now().Sub(c.start)
	code := strconv.Itoa(c.status)
	h.m.Requests.WithLabelValues(c.team, c.model, code, c.cache).Inc()
	h.m.Duration.WithLabelValues(c.team, c.model, c.cache).Observe(elapsed.Seconds())
	if c.cache != "HIT" && c.upstream {
		h.m.Tokens.WithLabelValues(c.team, c.model, "prompt").Add(float64(c.usage.PromptTokens))
		h.m.Tokens.WithLabelValues(c.team, c.model, "completion").Add(float64(c.usage.CompletionTokens))
	}
	if c.ttft > 0 {
		h.m.TTFT.WithLabelValues(c.model).Observe(c.ttft.Seconds())
	}
	if c.upstream || c.cache == "HIT" {
		h.ledger.Record(store.UsageRecord{TS: c.start.UTC(), RequestID: c.id, TeamID: c.team, Model: c.model,
			PromptTokens: c.usage.PromptTokens, CompletionTokens: c.usage.CompletionTokens,
			Cached: c.cache == "HIT", Status: c.status, LatencyMS: int(elapsed.Milliseconds())})
	}
	sc := trace.SpanContextFromContext(ctx)
	// Prompts and completions are never logged: only sizes and outcomes.
	slog.Info("request", "request_id", c.id, "trace_id", sc.TraceID().String(), "team", c.team, "model", c.model,
		"pool", c.pool, "status", c.status, "cache", c.cache, "prompt_tokens", c.usage.PromptTokens,
		"completion_tokens", c.usage.CompletionTokens, "latency_ms", elapsed.Milliseconds(), "ttft_ms", c.ttft.Milliseconds(),
		"upstream_wait_ms", c.wait.Milliseconds())
}

func requestID(r *http.Request) string {
	if id := r.Header.Get("X-Request-Id"); id != "" && len(id) <= 64 {
		return id
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
