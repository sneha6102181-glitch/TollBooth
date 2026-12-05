# Tollbooth

> Internal teams share a self-hosted LLM. Tollbooth meters every request, shows cost per team
> and cost per 1K tokens, enforces budgets, autoscales inference on real demand, and blocks
> infra changes that blow the budget in CI. When something breaks, an AI SRE agent
> investigates and proposes a fix, but it can only act inside strict guardrails with human
> approval and a full audit trail.

**Status:** under construction. Phase 1 (cluster + model serving) is done.

## Quickstart
```bash
make check-tools   # prerequisites + Docker memory
make up            # kind cluster (Terraform) + model pools, ~90 s after first download
make smoke         # both pools answer and expose Prometheus metrics
make down
```

See [docs/requirements.md](docs/requirements.md) for RAM/CPU requirements and [docs/adr](docs/adr) for design decisions.
