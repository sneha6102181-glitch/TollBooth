# Tollbooth

> Internal teams share a self-hosted LLM. Tollbooth meters every request, shows cost per team
> and cost per 1K tokens, enforces budgets, autoscales inference on real demand, and blocks
> infra changes that blow the budget in CI. When something breaks, an AI SRE agent
> investigates and proposes a fix, but it can only act inside strict guardrails with human
> approval and a full audit trail.

**Status:** under construction.
- **Phase 1** (done): cluster and model serving.
- **Phase 2** (done): Go gateway with metering, budgets and cache.

## Quickstart
```bash
make check-tools   # prerequisites + Docker memory
make up            # kind cluster (Terraform), model pools, Postgres/Valkey, gateway
make smoke         # end-to-end checks: models, auth, budgets, cache, streaming, ledger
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

## Design decisions
- [ADR-0001](docs/adr/0001-llama-cpp-over-ollama.md): llama.cpp server instead of Ollama.
- [ADR-0002](docs/adr/0002-two-model-pools.md): two model pools, weights mounted through a PV.
- [ADR-0004](docs/adr/0004-budget-enforcement.md): reserve-then-settle budgets in Valkey, Postgres ledger, fail closed.
- [ADR-0005](docs/adr/0005-response-cache.md): exact cache, team-scoped, `temperature: 0` only.

See [docs/requirements.md](docs/requirements.md) for RAM/CPU requirements.
