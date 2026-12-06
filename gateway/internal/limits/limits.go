// Package limits enforces per-team rate limits and monthly token budgets in
// Valkey/Redis, atomically, so limits hold across many gateway replicas.
package limits

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// GCRA (Generic Cell Rate Algorithm): a token bucket stored as ONE number, the
// "theoretical arrival time" (TAT) of the next request. O(1), one key per team,
// and it yields an exact Retry-After.
//
// KEYS[1] = cell key; ARGV = emission interval ms, burst tolerance ms, now ms
var gcraScript = redis.NewScript(`
local interval = tonumber(ARGV[1])
local tolerance = tonumber(ARGV[2])
local now = tonumber(ARGV[3])
local tat = tonumber(redis.call('GET', KEYS[1])) or now
if tat < now then tat = now end
local new_tat = tat + interval
local allow_at = new_tat - tolerance
if allow_at > now then
  return {0, math.ceil(allow_at - now)}  -- whole ms, rounded up: Redis truncates Lua numbers in replies
end
redis.call('SET', KEYS[1], new_tat, 'PX', math.ceil(new_tat - now) + 1000)
return {1, 0}
`)

// Budget reservation: check-and-increment in one atomic step. Without this, N
// concurrent requests could all pass a "used < limit" check and overspend.
// Returns {-1,0} when the counter is missing (Valkey restarted / evicted): the
// caller rebuilds it from the Postgres ledger and retries.
//
// KEYS[1] = monthly counter; ARGV = tokens to reserve, hard limit
var reserveScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then return {-1, 0} end
local used = tonumber(v)
local want = tonumber(ARGV[1])
if used + want > tonumber(ARGV[2]) then return {0, used} end
return {1, redis.call('INCRBY', KEYS[1], want)}
`)

// Settle: replace the reservation with actual usage (delta = actual - reserved).
// Never recreates a missing key: a lone negative delta would corrupt the rebuild.
var settleScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then return {0, 0} end
return {1, redis.call('INCRBY', KEYS[1], ARGV[1])}
`)

// LedgerSource provides the authoritative month-to-date usage for rebuilds.
type LedgerSource interface {
	MonthUsage(ctx context.Context, team string, monthStart time.Time) (int64, error)
}

type Limiter struct {
	rdb    redis.Cmdable
	ledger LedgerSource
	now    func() time.Time
}

func New(rdb redis.Cmdable, ledger LedgerSource) *Limiter {
	return &Limiter{rdb: rdb, ledger: ledger, now: time.Now}
}

// Keys use a {team} hash tag so a team's keys co-locate on one Redis Cluster slot.
func rateKey(team string) string { return fmt.Sprintf("tb:{%s}:rl", team) }
func budgetKey(team string, t time.Time) string {
	return fmt.Sprintf("tb:{%s}:budget:%s", team, t.UTC().Format("2006-01"))
}

// MonthStart returns the first instant of t's month in UTC (budget period).
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

type RateResult struct {
	Allowed    bool
	RetryAfter time.Duration
}

// Allow admits one request under rpm with the given burst.
func (l *Limiter) Allow(ctx context.Context, team string, rpm, burst int) (RateResult, error) {
	if rpm <= 0 {
		return RateResult{}, errors.New("rpm must be > 0")
	}
	if burst < 1 {
		burst = 1
	}
	interval := 60_000.0 / float64(rpm)
	tolerance := interval * float64(burst)
	res, err := gcraScript.Run(ctx, l.rdb, []string{rateKey(team)},
		interval, tolerance, l.now().UnixMilli()).Int64Slice()
	if err != nil {
		return RateResult{}, err
	}
	return RateResult{Allowed: res[0] == 1, RetryAfter: time.Duration(res[1]) * time.Millisecond}, nil
}

type Reservation struct {
	Allowed bool
	Used    int64 // committed tokens this month incl. this reservation (or current if denied)
	Amount  int64
	key     string
}

// Reserve atomically reserves n tokens of the team's monthly hard budget.
func (l *Limiter) Reserve(ctx context.Context, team string, n, hard int64) (Reservation, error) {
	now := l.now()
	key := budgetKey(team, now)
	for attempt := 0; attempt < 2; attempt++ {
		res, err := reserveScript.Run(ctx, l.rdb, []string{key}, n, hard).Int64Slice()
		if err != nil {
			return Reservation{}, err
		}
		if res[0] != -1 {
			return Reservation{Allowed: res[0] == 1, Used: res[1], Amount: n, key: key}, nil
		}
		if err := l.rebuild(ctx, team, key, now); err != nil {
			return Reservation{}, fmt.Errorf("rebuild budget counter: %w", err)
		}
	}
	return Reservation{}, errors.New("budget counter missing after rebuild")
}

// Settle converts a reservation into actual usage. Returns committed total.
func (l *Limiter) Settle(ctx context.Context, r Reservation, actual int64) (int64, error) {
	if !r.Allowed {
		return r.Used, nil
	}
	res, err := settleScript.Run(ctx, l.rdb, []string{r.key}, actual-r.Amount).Int64Slice()
	if err != nil {
		return 0, err
	}
	return res[1], nil
}

// Used returns the committed tokens this month (0 if counter not yet built).
func (l *Limiter) Used(ctx context.Context, team string) (int64, error) {
	v, err := l.rdb.Get(ctx, budgetKey(team, l.now())).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return v, err
}

// rebuild seeds the counter from the ledger. SET NX: if several replicas race,
// the first value wins and the others' reservations land on top of it.
// Known gap: ledger writes are async (~1s), so a rebuild can undercount by the
// last second of traffic. Documented in ADR-0004.
func (l *Limiter) rebuild(ctx context.Context, team, key string, now time.Time) error {
	used, err := l.ledger.MonthUsage(ctx, team, MonthStart(now))
	if err != nil {
		return err
	}
	// expire well after month end so late settles still land
	ttl := MonthStart(now).AddDate(0, 1, 7).Sub(now)
	return l.rdb.SetNX(ctx, key, used, ttl).Err()
}
