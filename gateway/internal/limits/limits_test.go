package limits

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type fakeLedger struct{ used int64 }

func (f fakeLedger) MonthUsage(context.Context, string, time.Time) (int64, error) { return f.used, nil }

func setup(t *testing.T, ledgerUsed int64) (*Limiter, *miniredis.Miniredis, *time.Time) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	l := New(rdb, fakeLedger{used: ledgerUsed})
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	return l, mr, &now
}

func TestGCRABurstThenThrottleThenRecover(t *testing.T) {
	l, _, now := setup(t, 0)
	ctx := context.Background()
	// 60 rpm = 1 request/second, burst 3
	for i := range 3 {
		if r, err := l.Allow(ctx, "search", 60, 3); err != nil || !r.Allowed {
			t.Fatalf("burst request %d denied: %+v %v", i, r, err)
		}
	}
	r, _ := l.Allow(ctx, "search", 60, 3)
	if r.Allowed || r.RetryAfter != time.Second {
		t.Fatalf("4th request: want denied with Retry-After=1s, got %+v", r)
	}
	*now = now.Add(time.Second)
	if r, _ := l.Allow(ctx, "search", 60, 3); !r.Allowed {
		t.Fatal("after 1s one more request should pass")
	}
	if r, _ := l.Allow(ctx, "other-team", 60, 3); !r.Allowed {
		t.Fatal("teams must have independent limits")
	}
}

// A client that waits exactly Retry-After must get through, also when the emission
// interval has a fractional millisecond (7 rpm = 8571.43 ms): Redis truncates Lua
// numbers in replies, so the script has to round the wait up, not down.
func TestRetryAfterIsEnoughWithFractionalInterval(t *testing.T) {
	l, _, now := setup(t, 0)
	ctx := context.Background()
	if r, _ := l.Allow(ctx, "search", 7, 1); !r.Allowed {
		t.Fatal("first request denied")
	}
	r, _ := l.Allow(ctx, "search", 7, 1)
	if r.Allowed {
		t.Fatal("second request at the same instant should be throttled")
	}
	*now = now.Add(r.RetryAfter)
	if r2, _ := l.Allow(ctx, "search", 7, 1); !r2.Allowed {
		t.Fatalf("denied again after waiting the advertised Retry-After %v (next wait %v)", r.RetryAfter, r2.RetryAfter)
	}
}

func TestReserveSettleAndHardLimit(t *testing.T) {
	l, _, _ := setup(t, 0)
	ctx := context.Background()
	r, err := l.Reserve(ctx, "search", 300, 1000)
	if err != nil || !r.Allowed || r.Used != 300 {
		t.Fatalf("reserve: %+v %v", r, err)
	}
	// request actually used 120 tokens: 180 returned to the budget
	if used, _ := l.Settle(ctx, r, 120); used != 120 {
		t.Fatalf("after settle used=%d want 120", used)
	}
	r2, _ := l.Reserve(ctx, "search", 900, 1000)
	if r2.Allowed || r2.Used != 120 {
		t.Fatalf("900 more must exceed 1000 hard limit: %+v", r2)
	}
	if used, _ := l.Settle(ctx, r2, 0); used != 120 {
		t.Fatalf("settling a denied reservation must be a no-op, got %d", used)
	}
}

// The property that matters: under concurrency, the hard limit is never exceeded.
func TestReserveIsAtomicUnderConcurrency(t *testing.T) {
	l, _, _ := setup(t, 0)
	ctx := context.Background()
	var ok atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := l.Reserve(ctx, "search", 10, 1000); err == nil && r.Allowed {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 100 {
		t.Fatalf("exactly 100 x 10 tokens fit in 1000, got %d admitted", ok.Load())
	}
	if used, _ := l.Used(ctx, "search"); used != 1000 {
		t.Fatalf("used=%d want 1000", used)
	}
}

func TestCounterRebuiltFromLedgerAfterValkeyLoss(t *testing.T) {
	l, mr, _ := setup(t, 700) // ledger says 700 tokens already used this month
	ctx := context.Background()
	r, err := l.Reserve(ctx, "search", 100, 1000)
	if err != nil || !r.Allowed || r.Used != 800 {
		t.Fatalf("first reserve should rebuild to 700 then add 100: %+v %v", r, err)
	}
	mr.FlushAll() // Valkey restart
	if used, _ := l.Settle(ctx, r, 50); used != 0 {
		t.Fatalf("settle on a missing key must not recreate it, got %d", used)
	}
	r2, _ := l.Reserve(ctx, "search", 400, 1000)
	if r2.Allowed {
		t.Fatalf("after rebuild 700+400 > 1000 must be denied: %+v", r2)
	}
	ttl := mr.TTL("tb:{search}:budget:2026-12")
	if ttl < 30*24*time.Hour {
		t.Fatalf("counter TTL should outlive the month, got %v", ttl)
	}
}

func TestMonthRollover(t *testing.T) {
	l, _, now := setup(t, 0)
	ctx := context.Background()
	r, _ := l.Reserve(ctx, "search", 1000, 1000)
	if !r.Allowed {
		t.Fatal("fill December budget")
	}
	*now = time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)
	if r, _ := l.Reserve(ctx, "search", 10, 1000); !r.Allowed || r.Used != 10 {
		t.Fatalf("new month starts fresh: %+v", r)
	}
}
