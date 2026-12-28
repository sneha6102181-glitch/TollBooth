# Tollbooth cost report: last 25m

Generated 2026-12-28 17:07 UTC from Prometheus. Data covers **0.4 h** of the 0.4 h window (gaps: cluster younger than the window, or restarts). Prices: `config/pricing.yaml` (simulated on-demand rates). Method: [ADR-0006](../docs/adr/0006-cost-model.md).

> CI benchmark: fresh cluster from main@217cb1a on a GitHub-hosted runner (4 vCPU), 20 min of synthetic chat traffic (teams search + support-bot, scripts/traffic.sh BATCH=0). Compare with other CI benchmarks, not with laptop reports.

## Summary

| | |
|---|---|
| LLM serving cost | $0.0236 |
| ...of which idle capacity | $0.0122 (51.5%) |
| Billable tokens served | 35,806 |
| Effective cost per 1K tokens (incl. idle) | $0.00066 |
| Compute cost per 1K tokens (busy only) | $0.00032 |
| Cache savings | $0.0301 |
| Whole cluster cost | $0.0670 (unallocated: $0.0196) |

## Teams

| Team | Requests | Billable tokens | Cache hit rate | Showback cost | Cache savings | Budget committed | 429 budget | 429 rate |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| analytics | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| loadtest | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| marketing | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| search | 1,171 | 248 | 99.7% | $0.0001 | $0.0301 | 0.0% | 0 | 0 |
| sre-agent | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| support-bot | 273 | 35,557 | n/a | $0.0111 | n/a | 4.5% | 0 | 0 |

Showback = each team's share of tokens x the *busy* cost of the pool it used. Idle capacity is not charged to teams; it is the platform's line item below.

## Model pools

| Pool | Cost | Idle cost | Avg utilization | Billable tokens | Effective $/1K | p95 latency |
|---|---:|---:|---:|---:|---:|---:|
| chat | $0.0236 | $0.0122 | 48.0% | 35,806 | $0.00066 | 3.87 s |

## Namespaces (all workloads)

| Namespace | Cost | Requested-but-unused cost |
|---|---:|---:|
| serving | $0.0236 | $0.0117 |
| kube-system | $0.0126 | $0.0095 |
| monitoring | $0.0049 | $0.0027 |
| data | $0.0020 | $0.0018 |
| argocd | $0.0016 | $0.0008 |
| keda | $0.0013 | $0.0011 |
| gateway | $0.0012 | $0.0012 |
| sealed-secrets | $0.0002 | $0.0001 |
| local-path-storage | $0.0000 | n/a |

## Recommendations

- Nothing stands out.
