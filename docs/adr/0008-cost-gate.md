# ADR-0008: Gate infrastructure pull requests on their cost (Infracost + OPA)

Status: accepted (phase 5). Prices are Infracost's us-east-1 on-demand list prices,
measured 2026-12-06.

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
Rego. The policy has 9 unit tests (`opa test`), run by `make lint` locally and in CI.
- **OPA over Infracost's own guardrails/policies:** those live in Infracost Cloud, the
  hosted service, so the rules would sit outside the repo and outside code review. OPA is
  open source, unit-tested in CI, and the same engine used for admission policies.
- **Absolute and relative limits:** a fixed dollar limit alone lets small estimates grow
  fast in percent; a percentage alone lets large ones grow by a lot of dollars.
- **Fail closed on Infracost errors.** Infracost exits 0 when it can't parse or price a
  project and reports $0 for it. Found while testing: a run that couldn't read a var file
  gave `0 -> 0` and the policy passed it. A PR that broke the Terraform would have passed
  as a cost decrease. The policy now denies any run with project errors (9th unit test).

### 5. Limits set from measured diffs
| Change | Monthly | Policy |
|---|---|---|
| current estimate | $458.10 | |
| one more chat node (desired 1 → 2) | +$132.31 (+28.9%) → $590.40 | passes |
| chat nodes c7i.xlarge → c7i.4xlarge | +$390.92 (+85.3%) → $849.01 | fails all three limits |

Limits: total $600 (~30% headroom), $150 and 30% per change. The first guesses
($900 / $150 / 25%) were wrong both ways: 25% blocked adding one node, a routine change,
and $900 let the oversized pool through on the total. Of the $458.10: two system nodes
$151, one chat node $132, the EKS control plane $73, NAT $33, RDS $26, ElastiCache $19,
NLB $16, volumes $8. The batch node group is $0 at rest (scaled to zero). Usage-based
charges (NAT data, load balancer capacity units, backups) are not included.

### 4. A PR cannot loosen its own gate
The policy, the thresholds and the tools are checked out from the **base** branch. A PR
that raises the budget and the node size together is checked against the old budget;
the budget change has to be merged first, on its own, where a reviewer sees it.

PRs from forks get no secrets, so the job only runs for branches in this repository.

**Limit:** the workflow file itself comes from the PR (that is how `pull_request` works),
so a PR could edit `.github/workflows/infracost.yml` to skip the check. In a team repo that
is closed by CODEOWNERS on `.github/`, `policies/` and `config/` plus branch protection
requiring their review. In this one-person repo nobody else can review, so that part is
not enforced.

### 4b. Our policy, not Infracost Cloud's
The first real PR run failed for the wrong reason. `infracost comment` uploaded the
estimate to Infracost Cloud, which ran its own default policies (a tag policy, "consider
gp3 instead of gp2") and failed the step, so the OPA step never ran. The job now sets
`INFRACOST_ENABLE_CLOUD=false`: estimates stay in CI, and the only verdict is the policy
in this repo, which is code-reviewed and unit-tested. The comment is posted after the
policy, pass or fail. (The gp2 finding is real: EKS managed node groups default to gp2
root volumes. $6/month here; a launch template would switch them to gp3.)

The same run showed base and PR as two projects (-$458 and +$849), because Infracost names
a project after its path and the two checkouts live in different directories. Both runs
now pass `--project-name aws-eks-estimate`, so the diff is one project changing by +$391.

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
