# ADR-0006: Cost model: OpenCost allocation, busy vs idle split, showback by token share

- Status: accepted
- Date: 2026-12-06

## Context
The platform has to answer: what does a token cost? What does each team spend? How much
are we paying for capacity nobody uses? Tokens are metered by the gateway. Infrastructure
cost belongs to pods and nodes. Something has to join the two.

## Decision
1. **Prices.** `config/pricing.yaml` is the only place prices live: OpenCost's default
   custom-provider rates (AWS m5-derived), $0.031611 per vCPU-hour and $0.004237 per
   GiB-hour. It is passed straight to OpenCost as a Helm values overlay.
2. **Allocation.** OpenCost charges each container `max(request, usage) × price`.
   Recording rules turn that into `tollbooth:container_cost_per_hour:usd`, then roll it
   up per namespace and per model pool (via the `tollbooth.dev/pool` pod label, which
   kube-state-metrics exposes).
3. **Busy vs idle.** Pool utilisation = CPU used / CPU requested.
   `busy = pool cost × utilisation`, `idle = pool cost × (1 − utilisation)`.
4. **Two unit costs:**
   - *Effective $/1K tokens* = pool cost / tokens. This is what the platform actually pays,
     idle capacity included.
   - *Compute $/1K tokens* = busy cost / tokens. This is the marginal cost of serving a token.

   The gap between them is the money that autoscaling and scale-to-zero (phase 4) can recover.
5. **Showback.** Each team is shown `its share of a pool's tokens × that pool's busy cost`.
   Idle capacity stays on the platform's books ("Waste" dashboard) and is not spread
   across teams.
6. **Cache savings** = avoided tokens × the last known *compute* $/1K for that pool.
7. **Joining tokens to pools** uses an info metric, `tollbooth_model_info{model,pool} 1`,
   exported by the gateway. This is the standard Prometheus pattern for adding labels
   through a join, instead of hard-coding a model→pool map in PromQL.

## Why
- **CPU as the busy signal.** llama.cpp on CPU is compute-bound while decoding and close to
  0 % CPU when idle, so CPU used/requested tracks "doing work" well. Memory can't serve
  this purpose: the model weights sit in RAM whether or not anyone is calling it.
- **Idle not charged to teams.** If idle is spread across teams, a team's bill rises when
  *another* team stops using the platform. Teams can't act on that, so the signal is
  useless to them. Keeping idle separate gives the platform team a clear target: reduce
  idle with autoscaling. It also gives teams a stable price that tracks their own usage.
- **Cache savings at compute cost.** Valuing saved tokens at the effective cost would inflate
  the savings with idle capacity that the cache did nothing to remove.

## Consequences and limitations
- Utilisation is applied to the whole pod cost, memory included. Memory is reserved
  whether busy or not, so the model *slightly overstates* idle cost for memory. This is a
  deliberate simplification, stated in the dashboards.
- On a 12-vCPU laptop node, most node cost is **unallocated** (nothing requested it). That's
  reported honestly as `tollbooth:cluster_unallocated_cost_per_hour:usd`. On a real
  cluster it is the bin-packing and rightsizing target.
- Unit costs use 5-minute rates, so they're noisy at low traffic and blank with no traffic
  (dividing by zero tokens). Weekly figures in the cost report integrate the hourly rates
  over the window instead.
- Spend integrals assume the 30 s rule-evaluation interval (`samples × 30 / 3600`). If that
  interval changes, `RULE_INTERVAL_S` in `tools/cost_report.py` and the dashboard
  expressions must change with it.
- **Double counting found while building this.** OpenCost re-exports kube-state-metrics series
  such as `kube_pod_container_resource_requests` and `kube_pod_labels`. Counting both doubled
  CPU requests (serving showed 10 vCPU requested instead of 5) and halved the reported pool
  utilisation. That made "requested-but-unused" cost larger than the namespace's total cost,
  which is impossible and is how the bug was noticed. The `emitKsmV1MetricsOnly` chart flag did
  not stop the re-export, so every rule now selects `job="kube-state-metrics"`. Lesson: check
  derived cost figures against an invariant (idle ≤ total) and against hand arithmetic.
- Shared overhead (gateway, Postgres, monitoring) is visible per namespace but not
  allocated to teams. Allocating it by request share would be the next step towards full
  chargeback.
