package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/auth"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/cache"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/config"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/limits"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/meter"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

// ---- fakes ---------------------------------------------------------------

type fakeAuth map[string]string

func (f fakeAuth) Team(_ context.Context, key string) (string, error) {
	if t, ok := f[key]; ok {
		return t, nil
	}
	return "", auth.ErrInvalidKey
}

type fakeTeams map[string]store.Team

func (f fakeTeams) Get(id string) (store.Team, bool) { t, ok := f[id]; return t, ok }

type fakeLedger struct {
	mu   sync.Mutex
	recs []store.UsageRecord
}

func (f *fakeLedger) Record(r store.UsageRecord) { f.mu.Lock(); f.recs = append(f.recs, r); f.mu.Unlock() }
func (f *fakeLedger) MonthUsage(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}

// fakeModel imitates llama.cpp: fixed usage, SSE with a final usage chunk.
type fakeModel struct {
	calls    atomic.Int64
	lastAuth atomic.Value
	lastBody atomic.Value
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	f.lastAuth.Store(r.Header.Get("Authorization"))
	b, _ := io.ReadAll(r.Body)
	f.lastBody.Store(string(b))
	var req map[string]any
	_ = json.Unmarshal(b, &req)
	if req["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, tok := range []string{"Hel", "lo"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", tok)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Hello"}}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`)
}

type env struct {
	srv    *httptest.Server
	model  *fakeModel
	ledger *fakeLedger
	m      *meter.Metrics
	lim    *limits.Limiter
	mr     *miniredis.Miniredis
}

func newEnv(t *testing.T, team store.Team) *env {
	t.Helper()
	model := &fakeModel{}
	up := httptest.NewServer(model)
	t.Cleanup(up.Close)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	led := &fakeLedger{}
	cfg := config.Config{
		Upstreams: map[string]config.Upstream{
			"small": {Model: "small", Pool: "chat", URL: up.URL},
			"big":   {Model: "big", Pool: "batch", URL: "http://127.0.0.1:1"}, // nothing listens
		},
		DefaultMaxTok: 100, MaxTokCap: 1000, MaxBodyBytes: 1 << 20, UpstreamTimeout: 5 * time.Second,
	}
	m := meter.New(prometheus.NewRegistry())
	lim := limits.New(rdb, led)
	h := New(cfg, fakeAuth{"key-search": team.ID}, fakeTeams{team.ID: team}, lim, cache.New(rdb, time.Hour),
		led, m, http.DefaultClient, func(context.Context) error { return nil })
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	return &env{srv: srv, model: model, ledger: led, m: m, lim: lim, mr: mr}
}

var defaultTeam = store.Team{ID: "search", MonthlyTokenBudget: 100_000, SoftLimitPct: 80, RPM: 6000, Burst: 100}

func (e *env) post(t *testing.T, key, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/chat/completions", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func (e *env) used(t *testing.T) int64 {
	u, err := e.lim.Used(context.Background(), "search")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

const simple = `{"model":"small","messages":[{"role":"user","content":"hi"}]}`

// ---- tests ---------------------------------------------------------------

func TestAuthErrors(t *testing.T) {
	e := newEnv(t, defaultTeam)
	for key, code := range map[string]string{"": "missing_api_key", "wrong": "invalid_api_key"} {
		resp, body := e.post(t, key, simple)
		if resp.StatusCode != 401 || !strings.Contains(body, code) {
			t.Errorf("key %q: %d %s", key, resp.StatusCode, body)
		}
	}
	if e.model.calls.Load() != 0 {
		t.Fatal("unauthenticated requests must never reach the model")
	}
}

func TestHappyPathMetersAndSettles(t *testing.T) {
	e := newEnv(t, defaultTeam)
	resp, body := e.post(t, "key-search", simple)
	if resp.StatusCode != 200 || !strings.Contains(body, "Hello") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if got := e.model.lastAuth.Load().(string); got != "" {
		t.Fatalf("team API key leaked to model server: %q", got)
	}
	if !strings.Contains(e.model.lastBody.Load().(string), `"max_tokens":100`) {
		t.Fatalf("default max_tokens not injected: %s", e.model.lastBody.Load())
	}
	// reservation (estimate + 100) settled down to actual 20+5
	if u := e.used(t); u != 25 {
		t.Fatalf("budget used = %d, want 25 (actual usage, not the reservation)", u)
	}
	if v := testutil.ToFloat64(e.m.Tokens.WithLabelValues("search", "small", "completion")); v != 5 {
		t.Fatalf("completion tokens metric = %v", v)
	}
	if v := testutil.ToFloat64(e.m.Requests.WithLabelValues("search", "small", "200", "BYPASS")); v != 1 {
		t.Fatalf("requests metric = %v", v)
	}
	if len(e.ledger.recs) != 1 || e.ledger.recs[0].PromptTokens != 20 || e.ledger.recs[0].Cached {
		t.Fatalf("ledger = %+v", e.ledger.recs)
	}
}

func TestExactCacheHitIsFree(t *testing.T) {
	e := newEnv(t, defaultTeam)
	body := `{"model":"small","temperature":0,"messages":[{"role":"user","content":"capital of France?"}]}`
	r1, b1 := e.post(t, "key-search", body)
	r2, b2 := e.post(t, "key-search", body)
	if r1.Header.Get("X-Tollbooth-Cache") != "MISS" || r2.Header.Get("X-Tollbooth-Cache") != "HIT" || b1 != b2 {
		t.Fatalf("cache headers %q/%q", r1.Header.Get("X-Tollbooth-Cache"), r2.Header.Get("X-Tollbooth-Cache"))
	}
	if e.model.calls.Load() != 1 {
		t.Fatalf("model called %d times, want 1", e.model.calls.Load())
	}
	if u := e.used(t); u != 25 {
		t.Fatalf("cache hit must not consume budget: used=%d", u)
	}
	if v := testutil.ToFloat64(e.m.CacheSavedTokens.WithLabelValues("search", "small")); v != 25 {
		t.Fatalf("saved tokens = %v", v)
	}
	hot := `{"model":"small","temperature":0.8,"messages":[{"role":"user","content":"capital of France?"}]}`
	e.post(t, "key-search", hot)
	e.post(t, "key-search", hot)
	if e.model.calls.Load() != 3 {
		t.Fatal("temperature>0 requests must never be cached")
	}
}

func TestStreamingRelaysAndBillsUsage(t *testing.T) {
	e := newEnv(t, defaultTeam)
	_, body := e.post(t, "key-search", `{"model":"small","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if !strings.Contains(body, `"Hel"`) || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream not relayed: %s", body)
	}
	if strings.Contains(body, `"usage"`) {
		t.Fatal("usage chunk must be withheld when the client did not request it")
	}
	if u := e.used(t); u != 22 {
		t.Fatalf("stream billed %d, want 22 from the usage chunk", u)
	}
	_, body = e.post(t, "key-search", `{"model":"small","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	if !strings.Contains(body, `"usage"`) {
		t.Fatal("usage chunk must be forwarded when the client asked for it")
	}
	if n := testutil.CollectAndCount(e.m.TTFT); n != 1 {
		t.Fatalf("TTFT histogram series = %d", n)
	}
}

func TestBudgetSoftWarningAndHardLimit(t *testing.T) {
	team := defaultTeam
	team.MonthlyTokenBudget = 300 // each request reserves ~ 17+100 and settles to 25
	team.SoftLimitPct = 10
	e := newEnv(t, team)
	resp, _ := e.post(t, "key-search", simple)
	if resp.StatusCode != 200 || resp.Header.Get("X-Tollbooth-Budget-Warning") == "" {
		t.Fatalf("want 200 + soft warning, got %d %v", resp.StatusCode, resp.Header)
	}
	// big max_tokens no longer fits in what's left
	resp, body := e.post(t, "key-search", `{"model":"small","max_tokens":290,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 429 || !strings.Contains(body, "budget_exceeded") || !strings.Contains(body, "lower max_tokens") {
		t.Fatalf("want 429 budget_exceeded with hint, got %d %s", resp.StatusCode, body)
	}
	for range 20 { // spend the rest
		e.post(t, "key-search", `{"model":"small","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`)
	}
	if u := e.used(t); u > 300 {
		t.Fatalf("hard limit exceeded: used=%d > 300", u)
	}
	if v := testutil.ToFloat64(e.m.Rejections.WithLabelValues("search", "budget_exceeded")); v < 1 {
		t.Fatal("budget rejections not counted")
	}
}

func TestRateLimitReturnsRetryAfter(t *testing.T) {
	team := defaultTeam
	team.RPM, team.Burst = 60, 2
	e := newEnv(t, team)
	e.post(t, "key-search", simple)
	e.post(t, "key-search", simple)
	resp, body := e.post(t, "key-search", simple)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, "rate_limit_exceeded") {
		t.Fatalf("want 429 with Retry-After, got %d %s", resp.StatusCode, body)
	}
}

func TestModelRoutingAndPolicy(t *testing.T) {
	team := defaultTeam
	team.AllowedModels = []string{"small"}
	e := newEnv(t, team)
	resp, body := e.post(t, "key-search", `{"model":"nope","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 404 || !strings.Contains(body, "model_not_found") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp, body = e.post(t, "key-search", `{"model":"big","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestUpstreamFailureReleasesReservation(t *testing.T) {
	e := newEnv(t, defaultTeam) // "big" points at a closed port
	resp, body := e.post(t, "key-search", `{"model":"big","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 502 || !strings.Contains(body, "upstream_unavailable") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if u := e.used(t); u != 0 {
		t.Fatalf("failed request must not consume budget, used=%d", u)
	}
}

func TestConcurrentRequestsNeverOverspend(t *testing.T) {
	team := defaultTeam
	team.MonthlyTokenBudget = 1000 // each request reserves ~117, settles to 25
	e := newEnv(t, team)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); e.post(t, "key-search", simple) }()
	}
	wg.Wait()
	if u := e.used(t); u > 1000 {
		t.Fatalf("overspent under concurrency: %d > 1000", u)
	}
}
