# METADATA
# title: Cost gate for infrastructure changes
# description: >-
#   Evaluated in CI against `infracost diff --format json` for a pull request that changes
#   infra/aws-eks-estimate. Any message in `deny` fails the check. Thresholds live in
#   config/cost-policy.yaml, so a team can tune them without touching Rego.
package infracost

import data.cost_policy

# Infracost reports money as decimal strings.
total := to_number(input.totalMonthlyCost)

# null or missing when the base branch had no estimate yet: everything is new cost
past := to_number(input.pastTotalMonthlyCost) if {
	input.pastTotalMonthlyCost != null
} else := 0

increase := total - past

# sprintf passes whole numbers as integers, so %.2f can't be used: round to cents, print %v
usd(x) := sprintf("$%v", [round(x * 100) / 100])

signed_usd(x) := concat("", ["+", usd(x)]) if x >= 0

else := concat("", ["-", usd(abs(x))])

# Infracost exits 0 when it cannot parse or price a project, and reports $0 for it: a PR
# that breaks the Terraform would otherwise pass as a big cost decrease. Fail closed.
deny contains msg if {
	some project in input.projects
	some err in project.metadata.errors
	msg := sprintf("infracost could not price %s: %s", [project.name, err.message])
}

deny contains msg if {
	total > cost_policy.monthly_budget_usd
	msg := sprintf(
		"estimated total is %s/month, over the budget of %s/month",
		[usd(total), usd(cost_policy.monthly_budget_usd)],
	)
}

deny contains msg if {
	increase > cost_policy.max_increase_usd
	msg := sprintf(
		"this change adds %s/month; one change may add at most %s/month",
		[usd(increase), usd(cost_policy.max_increase_usd)],
	)
}

deny contains msg if {
	past > 0
	pct := (increase / past) * 100
	pct > cost_policy.max_increase_pct
	msg := sprintf(
		"this change raises the estimate by %v%%; one change may add at most %v%%",
		[round(pct * 10) / 10, cost_policy.max_increase_pct],
	)
}

# One line for the CI log and the PR comment, pass or fail.
summary := sprintf("%s/month -> %s/month (%s)", [usd(past), usd(total), signed_usd(increase)])
