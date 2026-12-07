# Tollbooth cost report: last 25m

Generated 2026-12-07 20:02 UTC from Prometheus. Data covers **0.3 h** of the 0.4 h window (gaps: cluster younger than the window, or restarts). Prices: `config/pricing.yaml` (simulated on-demand rates). Method: [ADR-0006](../docs/adr/0006-cost-model.md).

> CI benchmark: fresh cluster from main@7c29e04 on a GitHub-hosted runner (4 vCPU), 20 min of synthetic chat traffic (teams search + support-bot, scripts/traffic.sh BATCH=0). Compare with other CI benchmarks, not with laptop reports.

## Summary

| | |
|---|---|
| LLM serving cost | $0.0236 |
| ...of which idle capacity | $0.0131 (55.4%) |
| Billable tokens served | 38,703 |
| Effective cost per 1K tokens (incl. idle) | $0.00061 |
| Compute cost per 1K tokens (busy only) | $0.00027 |
| Cache savings | $0.0255 |
| Whole cluster cost | $0.0674 (unallocated: $0.0200) |

## Teams

| Team | Requests | Billable tokens | Cache hit rate | Showback cost | Cache savings | Budget committed | 429 budget | 429 rate |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| analytics | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| loadtest | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| marketing | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| search | 1,163 | 166 | 99.8% | $0.0001 | $0.0255 | 0.0% | 0 | 0 |
| sre-agent | n/a | n/a | n/a | n/a | n/a | n/a | 0 | 0 |
| support-bot | 300 | 38,537 | n/a | $0.0103 | n/a | 4.8% | 0 | 0 |

Showback = each team's share of tokens x the *busy* cost of the pool it used. Idle capacity is not charged to teams; it is the platform's line item below.

## Model pools

| Pool | Cost | Idle cost | Avg utilization | Billable tokens | Effective $/1K | p95 latency |
|---|---:|---:|---:|---:|---:|---:|
| chat | $0.0236 | $0.0131 | 44.6% | 38,703 | $0.00061 | 3.82 s |

## Namespaces (all workloads)

| Namespace | Cost | Requested-but-unused cost |
|---|---:|---:|
| serving | $0.0236 | $0.0126 |
| kube-system | $0.0126 | $0.0092 |
| monitoring | $0.0049 | $0.0026 |
| data | $0.0020 | $0.0017 |
| argocd | $0.0016 | $0.0007 |
| keda | $0.0013 | $0.0011 |
| gateway | $0.0012 | $0.0011 |
| sealed-secrets | $0.0002 | $0.0001 |
| local-path-storage | $0.0000 | n/a |

## Recommendations

- Nothing stands out.
