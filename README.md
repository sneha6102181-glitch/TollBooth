# Tollbooth

> Internal teams share a self-hosted LLM. Tollbooth meters every request, shows cost per team
> and cost per 1K tokens, enforces budgets, autoscales inference on real demand, and blocks
> infra changes that blow the budget in CI. When something breaks, an AI SRE agent
> investigates and proposes a fix, but it can only act inside strict guardrails with human
> approval and a full audit trail.

**Status:** under construction.
- **Phase 1** (done): cluster and model serving.
- **Phase 2** (done): Go gateway with metering, budgets and cache.
- **Phase 3** (done): observability and cost: Prometheus, Grafana, Loki, Tempo and OpenCost; cost per team and per 1K tokens; budget alerts.

## Quickstart
```bash
make check-tools   # prerequisites + Docker memory
make up            # kind cluster (Terraform), observability, model pools, Postgres/Valkey, gateway
make smoke         # end-to-end checks: models, auth, budgets, cache, streaming, ledger
make traffic       # 3 minutes of mixed multi-team traffic for the dashboards
make demo-budget   # a team blows its budget: warnings -> 429s -> alerts -> dashboard
make report        # cost report (markdown) for the last WINDOW=7d
make down
```

## Calling the gateway
Each team gets an API key (generated into `.secrets/api-keys.env` on first `make up`).
The gateway speaks the OpenAI API, so any OpenAI client works:

```bash
KEY=$(grep '^search=' .secrets/api-keys.env | cut -d= -f2)
curl -s localhost:8080/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"qwen2.5-0.5b-instruct","temperature":0,"messages":[{"role":"user","content":"Hi"}]}' -i
```

Response headers tell the caller where they stand:

| Header | Meaning |
|---|---|
| `X-Tollbooth-Team` | team resolved from the key |
| `X-Tollbooth-Cache` | `HIT` / `MISS` / `BYPASS` (only `temperature: 0`, non-streaming requests are cached) |
| `X-Tollbooth-Budget-Committed` / `-Limit` | monthly tokens committed (incl. this request's reservation) / hard limit |
| `X-Tollbooth-Budget-Warning` | present once the team passes its soft limit |
| `Retry-After` | on `429 rate_limit_exceeded` |

Over the hard budget, the response is `429` with `"code": "budget_exceeded"` and a message
saying how much budget is left.

## Where to look
| URL | What |
|---|---|
| http://localhost:3000 | Grafana (anonymous read-only; admin password in `.secrets/grafana-password`). Dashboards: **Unit economics**, **Team spend vs budget**, **Waste & idle capacity**. Logs (Loki) and traces (Tempo) are linked both ways via `trace_id`. |
| http://localhost:9090 | Prometheus: `tollbooth:*` recording rules, `/alerts` |
| http://localhost:8080 | the gateway (OpenAI API) |

## How cost is computed
Prices live in one file, [`config/pricing.yaml`](config/pricing.yaml): simulated on-demand rates
of $0.031611 per vCPU-hour and $0.004237 per GiB-hour. OpenCost prices every pod at
`max(request, usage) × price`. Prometheus recording rules then join that with the gateway's
token metrics:

- **Effective $/1K tokens:** what a model pool costs, idle time included, divided by the tokens it served.
- **Compute $/1K tokens:** only the *busy* share of the pool (CPU used / requested) per 1K tokens.
  The gap between the two is idle capacity.
- **Team showback:** each team's token share × the pool's busy cost. Idle capacity is the
  platform's line item, not spread across teams.
- **Cache savings:** tokens served from cache × compute $/1K.

The full reasoning, and two bugs found by checking the numbers against invariants, are in
[ADR-0006](docs/adr/0006-cost-model.md).

## Design decisions
- [ADR-0001](docs/adr/0001-llama-cpp-over-ollama.md): llama.cpp server instead of Ollama.
- [ADR-0002](docs/adr/0002-two-model-pools.md): two model pools, weights mounted through a PV.
- [ADR-0004](docs/adr/0004-budget-enforcement.md): reserve-then-settle budgets in Valkey, Postgres ledger, fail closed.
- [ADR-0005](docs/adr/0005-response-cache.md): exact cache, team-scoped, `temperature: 0` only.
- [ADR-0006](docs/adr/0006-cost-model.md): cost model: OpenCost allocation, busy vs idle split, showback by token share.

See [docs/requirements.md](docs/requirements.md) for RAM/CPU requirements.
