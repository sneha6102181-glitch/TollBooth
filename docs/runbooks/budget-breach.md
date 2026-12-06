# Runbook: team budget breach

**Alerts:** `TollboothBudgetSoftLimit` (warning) and `TollboothBudgetExhausted` (critical).

## What it means
- **Soft limit:** the team has committed more than its `soft_limit_pct` of the monthly token
  budget. Requests still succeed but carry an `X-Tollbooth-Budget-Warning` header.
- **Exhausted:** the gateway is answering `429 budget_exceeded`. The team's LLM features are
  down until the budget is raised or the month rolls over (UTC).

## Check
1. Grafana → **Tollbooth / Team spend vs budget**: committed vs limit, refusals, tokens/s.
2. Is it real usage or a runaway client? Compare the team's tokens/s with the previous days.
   A sudden step usually means a retry loop or a batch job.
3. Ledger, top request patterns:
   ```sql
   select date_trunc('hour', ts) h, count(*), sum(prompt_tokens+completion_tokens)
   from usage_ledger where team_id = '<team>' and ts > now() - interval '24 hours'
   group by 1 order by 1;
   ```
4. Gateway logs for the team (Grafana → Explore → Loki):
   `{namespace="gateway"} | json | team="<team>"`

## Act
- **Legitimate growth:** raise `monthly_token_budget` in `deploy/apps/gateway/teams.yaml` via
  PR. The ConfigMap hash changes, the gateway rolls out and re-seeds, and the new limit applies
  within `TEAM_REFRESH` (15 s).
- **Runaway client:** leave the limit in place. That's what it is for. Contact the team and
  point them at the request IDs in the logs.
- **Do not** edit counters in Valkey by hand. The Postgres ledger is the record, and the
  counter is rebuilt from it.

The SRE agent (phase 6+) diagnoses this alert but has no remediation for it. Raising a
budget is a business decision, so the agent proposes `escalate_to_human`.
