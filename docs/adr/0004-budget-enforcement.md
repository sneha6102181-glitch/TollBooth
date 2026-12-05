# ADR-0004: Budget enforcement: reserve-then-settle in Valkey, Postgres ledger as record, fail closed

- Status: accepted
- Date: 2026-12-06

## Context
Teams get monthly token budgets. The gateway runs as several stateless replicas and
must enforce a **hard** limit (HTTP 429) without adding noticeable latency.
The real token count is only known **after** the model responds.

## Options considered
1. **Check after the response** (`used < limit` before forwarding, add usage afterwards).
   Simple, but N concurrent requests all pass the check at once. With 50 parallel
   requests a team can overshoot its budget by 50 × max_tokens.
2. **Postgres row lock per team** (`SELECT ... FOR UPDATE`). Correct, but puts a DB
   round-trip and lock contention on every request.
3. **Reserve-then-settle in Valkey** (chosen).

## Decision
- On admission, a Lua script atomically checks `committed + reservation <= hard` and
  increments. The reservation is the worst case: `prompt estimate (chars/3) + max_tokens`.
- After the response, a second script adds `actual - reservation`. That releases the
  unused part. A failed upstream call settles to 0.
- The gateway **always sets `max_tokens`** (default 256, cap 2048). Otherwise the worst
  case would be the whole context window and reservations would be meaningless.
- Counters are keyed per team per month (`tb:{team}:budget:2026-12`). A new month
  starts fresh, with no reset job.
- Every request is written to `usage_ledger` in Postgres **asynchronously** (batched
  COPY, 1 s / 500 rows). The ledger is the billing record.
- If a counter is missing (Valkey restarted or evicted), the reserve script says so and
  the gateway rebuilds it from the ledger with `SET NX`, then retries.
- If Valkey is unreachable: **fail closed** (`FAIL_OPEN=false`, HTTP 503).

## Why
- One atomic script per phase means no race window. `TestReserveIsAtomicUnderConcurrency`
  sends 200 concurrent reservations against a 1,000-token budget: exactly 100 × 10 are
  admitted.
- Valkey keeps the latency cost to two round-trips of well under a millisecond. Postgres
  stays off the hot path.
- Verified live on 2026-12-06: Valkey restarted, counter gone, the next request rebuilt
  it from the ledger (185 tokens), and after settling the counter equalled the ledger
  exactly (223 = 223).
- Fail closed: a budget is a financial control. Failing open would turn an outage into
  unmetered spend. Teams that prefer availability can flip `FAIL_OPEN`; the trade-off
  is explicit and counted in `tollbooth_limiter_errors_total`.

## Consequences and known gaps
- **Over-reservation.** A request with `max_tokens=2048` that uses 30 tokens briefly holds
  2,078 tokens of budget. Near the hard limit, a large `max_tokens` is refused even if the
  real answer would have fit. The 429 message tells the client to lower `max_tokens`.
- **Rebuild can undercount** by whatever the ledger hasn't flushed yet (≤ ~1 s of traffic).
- **Ledger loss.** If the ledger buffer is full or Postgres is down, records are dropped
  rather than blocking requests. Each drop is counted in `tollbooth_ledger_dropped_total`
  and should page someone. A durable queue (e.g. NATS/Kafka) would close this gap at the
  cost of another component.
- **Key revocation.** The API key → team cache has a 60 s TTL, so a revoked key works for
  up to a minute.
- Postgres runs as a plain single-replica StatefulSet, not an operator such as CloudNativePG
  (saves ~200 MB on the laptop). There is no HA and no point-in-time recovery: acceptable
  for a demo, but the first thing to change for real use.
- `X-Tollbooth-Budget-Committed` reports the budget committed **at admission**, including
  this request's own reservation. It is not the final settled figure.
