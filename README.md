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
- **Phase 4** (done): autoscaling: KEDA on in-flight requests, batch pool scales to zero, gateway-side load balancing, k6 load tests.
- **Phase 5** (done): CI/CD and GitOps: Argo CD deploys from git, Sealed Secrets, signed gateway image pinned by digest, NetworkPolicies, cost gate on infra PRs, weekly cost benchmark in CI.

## Quickstart
```bash
make check-tools   # prerequisites + Docker memory
make up            # kind cluster (Terraform) + Argo CD, which deploys everything else from git (~400 s)
make smoke         # end-to-end checks: models, auth, budgets, cache, streaming, ledger
make traffic       # 3 minutes of mixed multi-team traffic for the dashboards
make demo-budget   # a team blows its budget: warnings -> 429s -> alerts -> dashboard
make demo-scale    # batch pool wakes from zero; chat pool scales 1 -> 3 under k6 load
make load-test RATE=2 HOLD=3m [FIXED=1]   # k6 against the chat pool, autoscaled or pinned
make report        # cost report (markdown) for the last WINDOW=7d
make lint          # everything CI lints (Go, manifests, shell, Terraform, cost policy tests)
make netpol-check  # probe 17 flows from inside the pods: allowed open, the rest blocked
make argocd-ui     # Argo CD on http://localhost:8081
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
| `X-Tollbooth-Upstream-Wait` | how long the request waited for a model replica (pool scaled to zero, or all slots busy) |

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

## How it scales
The gateway counts in-flight requests per model pool. KEDA scales the chat pool from 1 to 3
replicas (2 in-flight per replica = its llama.cpp slots) and the batch pool from 0 to 1. A
request for a pool with no ready replica waits in the gateway until one is up. The gateway
also does the load balancing: it sends each request to the least-loaded replica, up to its
slot count, and queues the rest. kube-proxy's random, per-connection choice left queued
requests stranded on the old replica during scale-out.

Measured with k6 at 2 req/s, where one chat replica completes ~1.2 req/s
([ADR-0003](docs/adr/0003-queue-depth-autoscaling.md)):

| Chat pool | p50 | p95 |
|---|---|---|
| fixed 1 replica | 42.3 s | 75.6 s (84 requests dropped) |
| autoscaled 1→3, gateway balancing | 2.26 s | 10.4 s |
| fixed 3 replicas (always paying for peak) | 2.27 s | 4.46 s |

Batch cold start from zero: ~8 s end to end (model load 1.2-1.7 s). The idle floor of the
model pools dropped from $0.171/h to $0.0675/h (-60%).

## How it ships
Git is the source of truth. `make up` installs Argo CD and one root Application; Argo CD
deploys the other twelve from `main` (platform charts at pinned versions, the app
kustomizations), in sync waves, and undoes hand edits (a deleted NetworkPolicy came back
in 1 s). To deploy, merge.

```
PR ── ci: make lint, Go tests (-race, real Postgres)
   ── images: build, Trivy scan, SBOM          (gateway changes)
   ── infracost: price the EKS estimate, OPA   (infra changes)
merge to main
   ── images: push, cosign sign + SBOM attestation (keyless), verify
   ── github-actions[bot] commits the new digest to deploy/apps/gateway
Argo CD (polls every ~60 s) ── rolls it out
```

- **Secrets** are SealedSecrets in git; only the cluster's controller can decrypt them. Its
  key is backed up to `.secrets/` and restored on rebuild, so a new cluster decrypts the
  same files.
- **The gateway image** is referenced by digest, never a tag, and signed by the workflow
  that built it. Rollback is a `git revert` of the bot's deploy commit.
- **NetworkPolicies** default-deny the `serving`, `gateway` and `data` namespaces: model
  servers have no egress at all; Postgres and Valkey accept only the gateway.
- **Cost gate:** `infra/aws-eks-estimate` is Tollbooth described on AWS EKS (never applied).
  A PR that changes it gets an Infracost comment, and fails if it breaks the limits in
  `config/cost-policy.yaml`, read from the base branch so a PR can't loosen its own gate.
- **Weekly cost benchmark:** every Monday a workflow builds the whole stack from `main` on a
  fresh kind cluster in a GitHub runner (4 vCPU: up in 443 s), sends 20 minutes of the same
  synthetic chat traffic and commits `reports/ci-benchmark-<date>.md`. Same workload every
  week, so a change that makes $/1K tokens worse shows up as a jump between reports. First
  run: 1,467 requests, 0 errors, $0.00063 per 1K tokens incl. idle, 58% of the chat pool's
  cost idle, p95 3.83 s.
- **CLIs** in CI and on the laptop are the same ten binaries, sha256-pinned
  (`make tools`, `config/tools.lock`); third-party actions are pinned to commit SHAs.

Details: [ADR-0007](docs/adr/0007-gitops-and-supply-chain.md),
[ADR-0008](docs/adr/0008-cost-gate.md). Runbooks: [deploys](docs/runbooks/gitops.md),
[cost gate](docs/runbooks/cost-gate.md), [NetworkPolicies](docs/runbooks/network-policy.md).

## Design decisions
- [ADR-0001](docs/adr/0001-llama-cpp-over-ollama.md): llama.cpp server instead of Ollama.
- [ADR-0002](docs/adr/0002-two-model-pools.md): two model pools, weights mounted through a PV.
- [ADR-0003](docs/adr/0003-queue-depth-autoscaling.md): autoscale on in-flight requests, scale batch to zero, balance in the gateway.
- [ADR-0004](docs/adr/0004-budget-enforcement.md): reserve-then-settle budgets in Valkey, Postgres ledger, fail closed.
- [ADR-0005](docs/adr/0005-response-cache.md): exact cache, team-scoped, `temperature: 0` only.
- [ADR-0006](docs/adr/0006-cost-model.md): cost model: OpenCost allocation, busy vs idle split, showback by token share.
- [ADR-0007](docs/adr/0007-gitops-and-supply-chain.md): Argo CD from git, Sealed Secrets, keyless-signed images pinned by digest, default-deny NetworkPolicies.
- [ADR-0008](docs/adr/0008-cost-gate.md): Infracost diff + OPA policy on infra PRs; limits read from the base branch.

See [docs/requirements.md](docs/requirements.md) for RAM/CPU requirements.
