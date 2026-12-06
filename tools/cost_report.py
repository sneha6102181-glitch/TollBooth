#!/usr/bin/env python3
"""Generate the Tollbooth cost report (markdown) from Prometheus.

Usage:
  python tools/cost_report.py [--prom http://localhost:9090] [--window 7d] [--out reports/]

Every figure is computed from the recording rules in
deploy/platform/observability/rules-cost.yaml, which in turn use the prices in
config/pricing.yaml. Stdlib only, so it runs anywhere Python 3.10+ does
(including the weekly GitHub Action).
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import re
import sys
import urllib.parse
import urllib.request
from pathlib import Path

RULE_INTERVAL_S = 30  # evaluation interval of the tollbooth.cost.* rule groups


class Prom:
    def __init__(self, base: str):
        self.base = base.rstrip("/")

    def query(self, q: str) -> list[dict]:
        url = f"{self.base}/api/v1/query?" + urllib.parse.urlencode({"query": q})
        with urllib.request.urlopen(url, timeout=30) as r:
            body = json.load(r)
        if body.get("status") != "success":
            raise RuntimeError(f"query failed: {q}: {body}")
        return body["data"]["result"]

    def by(self, q: str, label: str) -> dict[str, float]:
        return {s["metric"].get(label, ""): float(s["value"][1]) for s in self.query(q)}

    def scalar(self, q: str) -> float | None:
        res = self.query(q)
        return float(res[0]["value"][1]) if res else None


def integrate(series: str, window: str) -> str:
    """USD/hour recording rule -> USD spent over the window (sum of samples x interval).

    `x == x` drops NaN samples (NaN != NaN): a single NaN, e.g. from a scrape gap,
    would otherwise turn the whole window's sum into NaN.
    """
    return f"sum_over_time(({series} == {series})[{window}:{RULE_INTERVAL_S}s]) * {RULE_INTERVAL_S} / 3600"


def usd(v: float | None, digits: int = 4) -> str:
    return "n/a" if v is None or v != v else f"${v:,.{digits}f}"


def num(v: float | None) -> str:
    return "n/a" if v is None or v != v else f"{v:,.0f}"


def pct(v: float | None) -> str:
    return "n/a" if v is None or v != v else f"{v * 100:.1f}%"


def window_hours(window: str) -> float:
    m = re.fullmatch(r"(\d+)([mhdw])", window)
    if not m:
        raise SystemExit("--window must look like 30m, 24h, 7d or 2w")
    return int(m[1]) * {"m": 1 / 60, "h": 1, "d": 24, "w": 168}[m[2]]


def build(p: Prom, window: str, note: str = "") -> str:
    hours = window_hours(window)
    now = dt.datetime.now(dt.timezone.utc)

    # coverage: how much of the window actually has data (cluster may be younger than the window)
    covered = p.scalar(f"count_over_time(tollbooth:cluster_cost_per_hour:usd[{window}])") or 0
    covered_h = covered * RULE_INTERVAL_S / 3600

    tokens = p.by(f"sum by (team) (increase(tollbooth_tokens_total[{window}]))", "team")
    requests = p.by(f"sum by (team) (increase(tollbooth_requests_total[{window}]))", "team")
    # one expression, so numerator and denominator come from the same evaluation instant
    # (two separate queries a moment apart produced a 101% hit rate)
    hit_rate = p.by(f"sum by (team) (increase(tollbooth_requests_total{{cache=\"HIT\"}}[{window}]))"
                    f" / sum by (team) (increase(tollbooth_requests_total{{cache=~\"HIT|MISS\"}}[{window}]))", "team")
    refused_budget = p.by(f"sum by (team) (increase(tollbooth_rejections_total{{reason=\"budget_exceeded\"}}[{window}]))", "team")
    refused_rate = p.by(f"sum by (team) (increase(tollbooth_rejections_total{{reason=\"rate_limit_exceeded\"}}[{window}]))", "team")
    team_cost = p.by(f"sum by (team) ({integrate('tollbooth:team_cost_per_hour:usd', window)})", "team")
    savings = p.by(f"sum by (team) ({integrate('tollbooth:team_cache_savings_per_hour:usd', window)})", "team")
    budget = p.by("tollbooth:team_budget_used:ratio", "team")
    teams = sorted(set(tokens) | set(requests) | set(budget) | set(refused_budget))

    pool_cost = p.by(f"sum by (pool) ({integrate('tollbooth:pool_cost_per_hour:usd', window)})", "pool")
    pool_idle = p.by(f"sum by (pool) ({integrate('tollbooth:pool_idle_cost_per_hour:usd', window)})", "pool")
    pool_util = p.by(f"avg_over_time(tollbooth:pool_utilization:ratio[{window}])", "pool")
    pool_tokens = p.by(f"sum by (pool) (increase(tollbooth_tokens_total[{window}]) * on (model) group_left (pool) max by (model, pool) (tollbooth_model_info))", "pool")
    p95 = p.by(f"histogram_quantile(0.95, sum by (le, model) (increase(tollbooth_request_duration_seconds_bucket{{cache!=\"HIT\"}}[{window}])))", "model")
    pools = sorted(pool_cost)

    ns_cost = p.by(f"sum by (namespace) ({integrate('tollbooth:namespace_cost_per_hour:usd', window)})", "namespace")
    ns_idle = p.by(f"sum by (namespace) ({integrate('tollbooth:namespace_idle_cost_per_hour:usd', window)})", "namespace")
    cluster = p.scalar(integrate("tollbooth:cluster_cost_per_hour:usd", window))
    unalloc = p.scalar(integrate("tollbooth:cluster_unallocated_cost_per_hour:usd", window))

    total_pool = sum(pool_cost.values())
    total_idle = sum(pool_idle.values())
    total_tokens = sum(pool_tokens.values())
    total_saved = sum(savings.values())
    eff_1k = total_pool / (total_tokens / 1000) if total_tokens else None
    comp_1k = (total_pool - total_idle) / (total_tokens / 1000) if total_tokens else None

    L: list[str] = []
    L += [f"# Tollbooth cost report: last {window}", "",
          f"Generated {now:%Y-%m-%d %H:%M} UTC from Prometheus. Data covers **{covered_h:.1f} h** of the "
          f"{hours:.1f} h window{' (gaps: cluster younger than the window, or restarts)' if covered_h < hours * 0.95 else ''}. "
          "Prices: `config/pricing.yaml` (simulated on-demand rates). Method: [ADR-0006](../docs/adr/0006-cost-model.md).", ""]
    if note:
        L += [f"> {note}", ""]
    L += ["## Summary", "",
          "| | |", "|---|---|",
          f"| LLM serving cost | {usd(total_pool)} |",
          f"| ...of which idle capacity | {usd(total_idle)} ({pct(total_idle / total_pool if total_pool else None)}) |",
          f"| Billable tokens served | {num(total_tokens)} |",
          f"| Effective cost per 1K tokens (incl. idle) | {usd(eff_1k, 5)} |",
          f"| Compute cost per 1K tokens (busy only) | {usd(comp_1k, 5)} |",
          f"| Cache savings | {usd(total_saved)} |",
          f"| Whole cluster cost | {usd(cluster)} (unallocated: {usd(unalloc)}) |", ""]
    L += ["## Teams", "",
          "| Team | Requests | Billable tokens | Cache hit rate | Showback cost | Cache savings | Budget committed | 429 budget | 429 rate |",
          "|---|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for t in teams:
        # hit rate among cacheable requests (temperature=0, non-streaming), same as the dashboard
        # a team that only got cache hits in the window has no token series: that's 0 tokens, not unknown
        tk = tokens.get(t, 0.0 if requests.get(t) else None)
        L.append(f"| {t} | {num(requests.get(t))} | {num(tk)} | "
                 f"{pct(hit_rate.get(t))} | {usd(team_cost.get(t, 0.0 if requests.get(t) else None))} | "
                 f"{usd(savings.get(t))} | {pct(budget.get(t))} | {num(refused_budget.get(t, 0))} | {num(refused_rate.get(t, 0))} |")
    L += ["", "Showback = each team's share of tokens x the *busy* cost of the pool it used. "
          "Idle capacity is not charged to teams; it is the platform's line item below.", ""]
    L += ["## Model pools", "",
          "| Pool | Cost | Idle cost | Avg utilization | Billable tokens | Effective $/1K | p95 latency |",
          "|---|---:|---:|---:|---:|---:|---:|"]
    model_of = {"chat": "qwen2.5-0.5b-instruct", "batch": "qwen2.5-1.5b-instruct"}
    for pl in pools:
        tk = pool_tokens.get(pl, 0)
        eff = pool_cost[pl] / (tk / 1000) if tk else None
        lat = p95.get(model_of.get(pl, ""))
        L.append(f"| {pl} | {usd(pool_cost[pl])} | {usd(pool_idle.get(pl))} | {pct(pool_util.get(pl))} | {num(tk)} | "
                 f"{usd(eff, 5)} | {'n/a' if lat is None or lat != lat else f'{lat:.2f} s'} |")
    L += ["", "## Namespaces (all workloads)", "", "| Namespace | Cost | Requested-but-unused cost |", "|---|---:|---:|"]
    for ns in sorted(ns_cost, key=lambda k: -ns_cost[k]):
        L.append(f"| {ns} | {usd(ns_cost[ns])} | {usd(ns_idle.get(ns))} |")
    L += ["", "## Recommendations", ""]
    recs = []
    for pl in pools:
        u = pool_util.get(pl)
        if u is not None and u < 0.2 and pool_idle.get(pl, 0) > 0:
            recs.append(f"- Pool **{pl}** averaged {pct(u)} utilization: {usd(pool_idle[pl])} of idle capacity. "
                        "Scale on queue depth with a lower floor, or scale to zero outside working hours.")
    for t in teams:
        if budget.get(t, 0) >= 0.8:
            recs.append(f"- Team **{t}** has committed {pct(budget[t])} of its monthly budget.")
        if refused_budget.get(t, 0) > 0:
            recs.append(f"- Team **{t}** was refused {num(refused_budget[t])} requests for budget: raise its budget or review usage.")
    if unalloc and cluster and unalloc / cluster > 0.5:
        recs.append(f"- {pct(unalloc / cluster)} of node cost is unallocated: the node is oversized for the workload "
                    "(expected on a laptop; on a real cluster, rightsize the node group).")
    L += recs or ["- Nothing stands out."]
    return "\n".join(L) + "\n"


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--prom", default="http://localhost:9090")
    ap.add_argument("--window", default="7d")
    ap.add_argument("--out", default="reports")
    ap.add_argument("--stdout", action="store_true", help="print instead of writing a file")
    ap.add_argument("--note", default="", help="one line shown under the title (e.g. where the data came from)")
    a = ap.parse_args()
    md = build(Prom(a.prom), a.window, a.note)
    if a.stdout:
        print(md)
        return 0
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    path = out / f"cost-report-{dt.date.today():%Y-%m-%d}.md"
    path.write_text(md, encoding="utf-8", newline="\n")
    print(f"[cost-report] wrote {path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
