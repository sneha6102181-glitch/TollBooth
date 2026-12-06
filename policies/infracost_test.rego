package infracost_test

import data.infracost

policy := {"monthly_budget_usd": 1000, "max_increase_usd": 150, "max_increase_pct": 25}

diff(past, total) := {"pastTotalMonthlyCost": past, "totalMonthlyCost": total}

test_small_change_passes if {
	count(infracost.deny) == 0 with input as diff("600", "640") with data.cost_policy as policy
}

test_cost_decrease_passes if {
	count(infracost.deny) == 0 with input as diff("600", "300") with data.cost_policy as policy
	infracost.summary == "$600/month -> $300/month (-$300)" with input as diff("600", "300")
		with data.cost_policy as policy
}

test_cents_are_kept if {
	infracost.summary == "$437.51/month -> $462/month (+$24.49)" with input as diff("437.512", "462.0")
		with data.cost_policy as policy
}

test_increase_over_dollar_limit_denied if {
	# +$160 is 16%: only the dollar limit trips
	d := infracost.deny with input as diff("1000", "1160") with data.cost_policy as {
		"monthly_budget_usd": 5000, "max_increase_usd": 150, "max_increase_pct": 25,
	}
	count(d) == 1
	some m in d
	contains(m, "adds $160/month")
}

test_increase_over_percent_limit_denied if {
	# +$100 on $200 is 50%: under the dollar limit, over the percentage
	d := infracost.deny with input as diff("200", "300") with data.cost_policy as policy
	count(d) == 1
	some m in d
	contains(m, "by 50%")
}

test_over_budget_denied_even_without_increase if {
	d := infracost.deny with input as diff("1200", "1200") with data.cost_policy as policy
	count(d) == 1
	some m in d
	contains(m, "over the budget")
}

test_new_estimate_counts_as_all_new_cost if {
	# no estimate on the base branch: +$400 trips the dollar limit, the percentage is skipped
	d := infracost.deny with input as {"pastTotalMonthlyCost": null, "totalMonthlyCost": "400"}
		with data.cost_policy as policy
	count(d) == 1
	some m in d
	contains(m, "adds $400/month")
}

test_infracost_error_denied if {
	# shape of a real run that could not read a var file: exit 0, $0, an error per project
	d := infracost.deny with input as {
		"pastTotalMonthlyCost": "0", "totalMonthlyCost": "0",
		"projects": [{"name": "infra/aws-eks-estimate", "metadata": {"errors": [
			{"code": 102, "message": "could not stat provided var file", "isError": true},
		]}}],
	}
		with data.cost_policy as policy
	count(d) == 1
	some m in d
	contains(m, "could not price infra/aws-eks-estimate")
}

test_summary_line if {
	infracost.summary == "$600/month -> $640/month (+$40)" with input as diff("600", "640")
		with data.cost_policy as policy
}
