# Tollbooth cost report: last 25m

Generated 2026-12-06 17:04 UTC from Prometheus. Data covers **0.4 h** of the 0.4 h window (gaps: cluster younger than the window, or restarts). Prices: `config/pricing.yaml` (simulated on-demand rates). Method: [ADR-0006](../docs/adr/0006-cost-model.md).

> CI benchmark: fresh cluster from main@c792e43 on a GitHub-hosted runner (4 vCPU), 20 min of synthetic chat traffic (teams search + support-bot, scripts/traffic.sh BATCH=0). Compare with other CI benchmarks, not with laptop reports.

## Summary

| | |
|---|---|
| LLM serving cost | $0.0247 |
| ...of which idle capacity | $0.0144 (58.2%) |
| Billable tokens served | 39,370 |
| Effective cost per 1K tokens (incl. idle) | $0.00063 |
| Compute cost per 1K tokens (busy only) | $0.00026 |
| Cache savings | $0.0246 |
| Whole cluster cost | $0.0706 (unallocated: $0.0209) |

## Teams

| Team | Requests | Billable tokens | Cache hit rate | Showback cost | Cache savings | Budget committed | 429 budget | 429 rate |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| analytics | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| loadtest | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| marketing | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| search | 1,164 | 249 | 99.7% | $0.0001 | $0.0246 | 0.0% | 0 | 0 |
| sre-agent | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| support-bot | 300 | 39,121 | n/a | $0.0100 | n/a | 4.9% | 0 | 0 |

Showback = each team's share of tokens x the *busy* cost of the pool it used. Idle capacity is not charged to teams; it is the platform's line item below.

## Model pools

| Pool | Cost | Idle cost | Avg utilization | Billable tokens | Effective $/1K | p95 latency |
|---|---:|---:|---:|---:|---:|---:|
| chat | $0.0247 | $0.0144 | 41.8% | 39,370 | $0.00063 | 3.83 s |

## Namespaces (all workloads)

| Namespace | Cost | Requested-but-unused cost |
|---|---:|---:|
| serving | $0.0247 | $0.0139 |
| kube-system | $0.0132 | $0.0096 |
| monitoring | $0.0051 | $0.0028 |
| data | $0.0021 | $0.0018 |
| argocd | $0.0018 | $0.0008 |
| keda | $0.0014 | $0.0012 |
| gateway | $0.0012 | $0.0012 |
| sealed-secrets | $0.0002 | $0.0001 |
| local-path-storage | $0.0000 | n/a |

## Recommendations

- Nothing stands out.
