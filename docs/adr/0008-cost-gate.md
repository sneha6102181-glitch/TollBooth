# ADR-0008: Gate infrastructure pull requests on their cost (Infracost + OPA)

Status: accepted (phase 5). The thresholds in `config/cost-policy.yaml` are placeholders
until the first real Infracost run of the estimate; this ADR will record that number.

## Context
Phases 3 and 4 measure what the platform costs after the fact (OpenCost, the weekly
report). Nothing stops a change that makes it more expensive from being merged: a bigger
node type or a higher minimum replica count looks like any other one-line diff in review.
The cheapest time to catch a cost increase is before merge, in the pull request, with the
number next to the diff.

A kind cluster has no price list, so Infracost has nothing to price. It needs real cloud
resources described in Terraform.

## Decision

### 1. A production-shaped estimate, never applied
`infra/aws-eks-estimate` describes Tollbooth on AWS EKS: control plane, node groups for
the platform, the chat pool (1-3 nodes) and the batch pool (desired 0: scale to zero),
RDS PostgreSQL for the ledger, ElastiCache Valkey, an NLB, one NAT gateway, gp3 volumes for
Prometheus and Loki. Sizes come from the requests in the kind cluster. The mapping is at
the top of `main.tf`. It validates without AWS credentials and is never applied: its only
job is to be the thing a pull request changes when the platform's shape changes.

### 2. Price the PR against its base branch
`.github/workflows/infracost.yml` runs on PRs that touch the estimate, the policy or its
thresholds. It prices the base branch, diffs the PR against it, writes the diff to the job
summary and posts (or updates) one PR comment.

### 3. The decision is an OPA policy, the thresholds are config
`policies/infracost.rego` reads `infracost diff --format json` and denies when:
- the total exceeds `monthly_budget_usd`,
- one change adds more than `max_increase_usd` per month,
- or more than `max_increase_pct` of the current estimate.

Thresholds live in `config/cost-policy.yaml`, so changing a budget does not mean editing
Rego. The policy has 8 unit tests (`opa test`), run by `make lint` locally and in CI.
- **OPA over Infracost's own guardrails/policies:** those live in Infracost Cloud, the
  hosted service, so the rules would sit outside the repo and outside code review. OPA is
  open source, unit-tested in CI, and the same engine used for admission policies.
- **Absolute and relative limits:** a fixed dollar limit alone lets small estimates grow
  fast in percent; a percentage alone lets large ones grow by a lot of dollars.

### 4. A PR cannot loosen its own gate
The policy, the thresholds and the tools are checked out from the **base** branch. A PR
that raises the budget and the node size together is checked against the old budget;
the budget change has to be merged first, on its own, where a reviewer sees it.

PRs from forks get no secrets, so the job only runs for branches in this repository.

## Consequences
- A deliberate cost increase needs two reviewed PRs (raise the budget, then make the
  change). That friction is the point: someone signs off on the money.
- The estimate can drift from what the cluster really runs. Nothing checks that the EKS
  sizes still match the kind requests; a PR that changes requests should update both.
- Infracost needs an API key (free tier) for its pricing API, stored as the
  `INFRACOST_API_KEY` repository secret. Without it the check fails rather than passes.
- Prices are AWS list prices from Infracost, not this project's simulated
  `config/pricing.yaml` rates (ADR-0006): the gate compares cloud estimates with each
  other, the dashboards compare the laptop with itself.
