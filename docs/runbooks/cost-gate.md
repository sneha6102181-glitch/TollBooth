# Runbook: a pull request failed its cost check

Workflow: `.github/workflows/infracost.yml`. Design: [ADR-0008](../adr/0008-cost-gate.md).

## Read the result
- The PR comment from Infracost lists each resource whose monthly cost changed.
- The job summary has the one-line verdict, `$<before>/month -> $<after>/month (+$<delta>)`,
  and the `deny` messages: over the total budget, over the per-change dollar limit, or over
  the per-change percentage. Limits are in `config/cost-policy.yaml`.

## Reproduce locally
```bash
make tools
export INFRACOST_ENABLE_CLOUD=false                                    # as in CI: nothing uploaded
git show origin/main:config/cost-policy.yaml > /tmp/base-policy.yaml   # CI uses the base branch's limits
git worktree add /tmp/base origin/main
bin/infracost breakdown --path /tmp/base/infra/aws-eks-estimate --project-name aws-eks-estimate \
  --format json --out-file /tmp/base.json
bin/infracost diff --path infra/aws-eks-estimate --project-name aws-eks-estimate \
  --compare-to /tmp/base.json --format json --out-file /tmp/diff.json
bin/opa eval -d policies/infracost.rego -d /tmp/base-policy.yaml -i /tmp/diff.json 'data.infracost.deny' --format pretty
git worktree remove /tmp/base
```
Needs `INFRACOST_API_KEY` in the environment (or `bin/infracost auth login` once).

## Then decide
1. **The increase is a mistake** (wrong instance type, a min size left at max): fix the PR.
2. **The increase is wanted:** open a separate PR that changes `config/cost-policy.yaml`,
   saying what the money buys. Merge it first; the cost check reads limits from the base
   branch, so raising them in the same PR has no effect. Then re-run the check.
3. **The estimate is wrong, not the change** (the EKS module no longer matches what the
   cluster runs): fix the estimate in its own PR so the diff stays readable.

## The check errors instead of passing or failing
- `No API key` / 401 from the pricing API: the `INFRACOST_API_KEY` repository secret is
  missing or expired. Settings → Secrets and variables → Actions.
- PR from a fork: the job is skipped on purpose (forks get no secrets).
- `terraform` parse errors: `terraform -chdir=infra/aws-eks-estimate validate` (no AWS
  credentials needed).
