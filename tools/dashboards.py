#!/usr/bin/env python3
"""Generate Tollbooth's Grafana dashboards (dashboards as code).

Usage: python tools/dashboards.py <output-dir>

Each dashboard is a list of rows of panels described in a few lines of Python;
this script expands them into Grafana's JSON model. The generated JSON is
committed (Grafana's sidecar and Argo CD consume files from git), and CI checks
it is up to date by regenerating and diffing. Stdlib only.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path

PROM = {"type": "prometheus", "uid": "prometheus"}
GRID_W = 24


def target(expr: str, legend: str = "", ref: str = "A", instant: bool = False) -> dict:
    t = {"datasource": PROM, "expr": expr, "legendFormat": legend or "__auto", "refId": ref}
    if instant:
        t["instant"], t["range"] = True, False
    return t


def panel(kind: str, title: str, exprs, *, w: int = 8, h: int = 8, unit: str = "short",
          desc: str = "", decimals: int | None = None, stack: bool = False,
          thresholds: list[tuple[float | None, str]] | None = None, minv=None, maxv=None,
          instant: bool = False) -> dict:
    """exprs: [(expr, legend), ...] or a single expr string."""
    if isinstance(exprs, str):
        exprs = [(exprs, "")]
    targets = [target(e, l, chr(ord("A") + i), instant) for i, (e, l) in enumerate(exprs)]
    steps = [{"color": c, "value": v} for v, c in (thresholds or [(None, "green")])]
    defaults: dict = {"unit": unit, "thresholds": {"mode": "absolute", "steps": steps}, "color": {"mode": "palette-classic"}}
    if decimals is not None:
        defaults["decimals"] = decimals
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    p: dict = {"type": kind, "title": title, "description": desc, "datasource": PROM, "targets": targets,
               "fieldConfig": {"defaults": defaults, "overrides": []}, "gridPos": {"w": w, "h": h}}
    if kind == "timeseries":
        defaults["custom"] = {"lineWidth": 2, "fillOpacity": 25 if stack else 8, "showPoints": "never",
                              "stacking": {"mode": "normal" if stack else "none", "group": "A"}}
        p["options"] = {"legend": {"displayMode": "table", "placement": "bottom", "calcs": ["lastNotNull", "mean"]},
                        "tooltip": {"mode": "multi", "sort": "desc"}}
    elif kind == "stat":
        defaults["color"] = {"mode": "thresholds"}
        p["options"] = {"reduceOptions": {"calcs": ["lastNotNull"]}, "colorMode": "value", "graphMode": "area",
                        "textMode": "value_and_name" if len(targets) > 1 or "{{" in str(exprs) else "value"}
    elif kind == "bargauge":
        defaults["color"] = {"mode": "thresholds"}
        p["options"] = {"reduceOptions": {"calcs": ["lastNotNull"]}, "orientation": "horizontal",
                        "displayMode": "gradient", "showUnfilled": True}
    elif kind == "table":
        p["options"] = {"showHeader": True}
        p["transformations"] = [{"id": "merge"}, {"id": "organize", "options": {
            "excludeByName": {"Time": True}, "renameByName": {f"Value #{t['refId']}": l for t, (_, l) in zip(targets, exprs)}}}]
        for t in targets:
            t["format"], t["instant"], t["range"] = "table", True, False
    return p


def text(title: str, md: str, w: int = 24, h: int = 4) -> dict:
    return {"type": "text", "title": title, "gridPos": {"w": w, "h": h}, "options": {"mode": "markdown", "content": md}}


def dashboard(uid: str, title: str, rows: list[list[dict]], desc: str, refresh: str = "30s") -> dict:
    panels, y, pid = [], 0, 1
    for row in rows:
        x, row_h = 0, 0
        for p in row:
            p = dict(p)
            p["id"] = pid
            pid += 1
            p["gridPos"] = {**p["gridPos"], "x": x, "y": y}
            x += p["gridPos"]["w"]
            row_h = max(row_h, p["gridPos"]["h"])
            if x > GRID_W:
                raise ValueError(f"{title}: row wider than {GRID_W}: {[q['title'] for q in row]}")
            panels.append(p)
        y += row_h
    return {"uid": uid, "title": title, "description": desc, "tags": ["tollbooth"], "timezone": "browser",
            "schemaVersion": 39, "version": 1, "editable": True, "refresh": refresh,
            "time": {"from": "now-3h", "to": "now"}, "panels": panels,
            "links": [{"title": "Tollbooth", "type": "dashboards", "tags": ["tollbooth"], "asDropdown": True}]}


USD_THRESH = [(None, "green")]
POOL = 'pool=~"$pool"'

# --------------------------------------------------------------------------- unit economics
unit = dashboard("tollbooth-unit-economics", "Tollbooth / Unit economics", desc=(
    "What a token costs. Effective = full pool cost incl. idle capacity / tokens served. "
    "Compute = only the busy share of the pool / tokens (marginal cost). See docs/adr/0006-cost-model.md."),
    rows=[
    [panel("stat", "Effective $ / 1K tokens", [("tollbooth:pool_cost_per_1k_tokens:usd", "{{pool}}")], w=5, h=5,
           unit="currencyUSD", decimals=4, desc="Pool cost (incl. idle) / billable tokens, last 5 min. Blank = no traffic."),
     panel("stat", "Compute $ / 1K tokens", [("tollbooth:pool_compute_cost_per_1k_tokens:usd", "{{pool}}")], w=5, h=5,
           unit="currencyUSD", decimals=5, desc="Busy share of pool cost / billable tokens."),
     panel("stat", "Cache hit rate", "sum(rate(tollbooth_requests_total{cache=\"HIT\"}[$__rate_interval])) / sum(rate(tollbooth_requests_total{cache=~\"HIT|MISS\"}[$__rate_interval]))",
           w=4, h=5, unit="percentunit", decimals=1, desc="Among cacheable (temperature=0, non-streaming) requests."),
     panel("stat", "Cache savings (range)", "sum(sum_over_time((tollbooth:team_cache_savings_per_hour:usd == tollbooth:team_cache_savings_per_hour:usd)[$__range:30s])) * 30 / 3600",
           w=5, h=5, unit="currencyUSD", decimals=4, desc="Avoided tokens x compute $/1K, integrated over the dashboard range (rules evaluate every 30s)."),
     panel("stat", "LLM serving $ / hour", "sum(tollbooth:pool_cost_per_hour:usd)", w=5, h=5, unit="currencyUSD", decimals=3)],
    [panel("timeseries", "$ per 1K tokens by pool", [
        ("tollbooth:pool_cost_per_1k_tokens:usd{" + POOL + "}", "effective {{pool}}"),
        ("tollbooth:pool_compute_cost_per_1k_tokens:usd{" + POOL + "}", "compute {{pool}}")],
           w=12, unit="currencyUSD", decimals=5, desc="The gap between the lines is idle capacity you pay for."),
     panel("timeseries", "Billable tokens / s by pool", [("tollbooth:pool_tokens:rate5m{" + POOL + "}", "{{pool}}")], w=12, unit="short")],
    [panel("timeseries", "Request latency (non-cached)", [
        ("tollbooth:request_latency_seconds:p50", "p50 {{model}}"), ("tollbooth:request_latency_seconds:p95", "p95 {{model}}")],
           w=12, unit="s"),
     panel("timeseries", "Time to first token p95 (streaming)", [("tollbooth:ttft_seconds:p95", "{{model}}")], w=12, unit="s")],
    [panel("timeseries", "Generation throughput (llama.cpp)", [("tollbooth:pool_generation_tokens_per_second{" + POOL + "}", "{{pool}}")],
           w=8, unit="short", desc="Completion tokens/s actually decoded by the model servers."),
     panel("timeseries", "Queue depth & in-flight", [
        ("tollbooth:pool_queue_depth{" + POOL + "}", "queued in llama.cpp {{pool}}"),
        ("sum by (pool) (tollbooth_upstream_inflight_requests{" + POOL + "})", "gateway in-flight {{pool}}"),
        ("sum by (pool) (tollbooth_gateway_queued_requests{" + POOL + "})", "queued in gateway {{pool}}")],
           w=8, unit="short", desc="In-flight = the KEDA signal. Excess requests wait in the gateway (FIFO) and go to the first free replica slot (ADR-0003)."),
     panel("timeseries", "Replicas by pool", [("tollbooth:pool_replicas:count{" + POOL + "}", "{{pool}}")], w=8, unit="short", decimals=0,
           desc="Available replicas. KEDA scales chat 1-3 on in-flight requests and batch 0-1 (ADR-0003).")],
    [panel("timeseries", "Cold-start wait p95 (scale from zero)", [("tollbooth:upstream_wait_seconds:p95{" + POOL + "}", "{{pool}}")],
           w=12, unit="s", desc="How long requests waited at the gateway for a pool to come up (15 min window). Only requests that waited count."),
     panel("timeseries", "Requests that waited for a pool / min", [
        ("sum by (pool) (rate(tollbooth_upstream_wait_seconds_count{" + POOL + "}[$__rate_interval])) * 60", "{{pool}}")],
           w=12, unit="short", desc="Cold starts are paid by these requests: the cost side of scale to zero.")],
])
unit["templating"] = {"list": [{"name": "pool", "type": "query", "datasource": PROM, "query": "label_values(tollbooth:pool_cost_per_hour:usd, pool)",
                                "includeAll": True, "multi": True, "current": {"text": "All", "value": "$__all"}, "refresh": 2}]}

# --------------------------------------------------------------------------- team spend
team = dashboard("tollbooth-team-spend", "Tollbooth / Team spend vs budget", desc=(
    "Showback per team: budget consumption, cost (busy model capacity split by token share), refusals."),
    rows=[
    [panel("bargauge", "Monthly budget committed", [("tollbooth:team_budget_used:ratio", "{{team}}")], w=12, h=9,
           unit="percentunit", minv=0, maxv=1, thresholds=[(None, "green"), (0.7, "yellow"), (1, "red")],
           desc="Committed tokens / hard limit. Soft limits are per team (70-80%)."),
     panel("table", "Budgets", [
        ("max by (team) (tollbooth_budget_used_tokens)", "committed tokens"),
        ("max by (team) (tollbooth_budget_limit_tokens{kind=\"soft\"})", "soft limit"),
        ("max by (team) (tollbooth_budget_limit_tokens{kind=\"hard\"})", "hard limit"),
        ("sum by (team) (increase(tollbooth_rejections_total{reason=\"budget_exceeded\"}[$__range]))", "429s budget (range)")],
           w=12, h=9)],
    [panel("timeseries", "Team cost $ / hour (showback)", [("tollbooth:team_cost_per_hour:usd", "{{team}}")], w=12, unit="currencyUSD",
           decimals=4, stack=True),
     panel("stat", "Team spend over range", [("sum_over_time((tollbooth:team_cost_per_hour:usd == tollbooth:team_cost_per_hour:usd)[$__range:30s]) * 30 / 3600", "{{team}}")],
           w=12, unit="currencyUSD", decimals=4, desc="Integrated showback cost over the dashboard time range.")],
    [panel("timeseries", "Billable tokens / s by team", [("sum by (team) (rate(tollbooth_tokens_total[$__rate_interval]))", "{{team}}")],
           w=8, stack=True),
     panel("timeseries", "Refusals by team & reason", [("sum by (team, reason) (rate(tollbooth_rejections_total[$__rate_interval])) * 60", "{{team}} {{reason}}")],
           w=8, unit="short", desc="Per minute. budget_exceeded = hard limit (429); rate_limit_exceeded = RPM limit."),
     panel("timeseries", "Requests by team & status", [("sum by (team, code) (rate(tollbooth_requests_total[$__rate_interval])) * 60", "{{team}} {{code}}")],
           w=8, unit="short")],
])

# --------------------------------------------------------------------------- waste / idle
waste = dashboard("tollbooth-waste", "Tollbooth / Waste & idle capacity", desc=(
    "Where money is spent on capacity nobody uses: idle model replicas, over-requested workloads, unallocated node capacity."),
    rows=[
    [panel("stat", "Cluster $ / hour", "tollbooth:cluster_cost_per_hour:usd", w=4, h=5, unit="currencyUSD", decimals=3),
     panel("stat", "Unallocated $ / hour", "tollbooth:cluster_unallocated_cost_per_hour:usd", w=5, h=5, unit="currencyUSD", decimals=3,
           desc="Node capacity no pod requested. On real clusters: rightsizing / bin-packing target."),
     panel("stat", "Idle model capacity $ / hour", "sum(tollbooth:pool_idle_cost_per_hour:usd)", w=5, h=5, unit="currencyUSD", decimals=3),
     panel("stat", "Idle share of LLM spend", "sum(tollbooth:pool_idle_cost_per_hour:usd) / sum(tollbooth:pool_cost_per_hour:usd)",
           w=5, h=5, unit="percentunit", decimals=0, thresholds=[(None, "green"), (0.5, "yellow"), (0.8, "red")]),
     panel("stat", "Idle model capacity, projected / month", "sum(tollbooth:pool_idle_cost_per_hour:usd) * 730", w=5, h=5,
           unit="currencyUSD", decimals=2, desc="Current idle rate x 730 h. What autoscaling / scale-to-zero (phase 4) attacks.")],
    [panel("timeseries", "Model pools: busy vs idle $ / hour", [
        ("tollbooth:pool_busy_cost_per_hour:usd", "busy {{pool}}"), ("tollbooth:pool_idle_cost_per_hour:usd", "idle {{pool}}")],
           w=12, unit="currencyUSD", decimals=4, stack=True),
     panel("timeseries", "Model pool utilization (CPU used / requested)", [("tollbooth:pool_utilization:ratio", "{{pool}}")],
           w=12, unit="percentunit", minv=0, maxv=1)],
    [panel("timeseries", "Cost by namespace $ / hour (OpenCost)", [("tollbooth:namespace_cost_per_hour:usd", "{{namespace}}")],
           w=12, unit="currencyUSD", decimals=4, stack=True),
     panel("timeseries", "Idle (requested - used) cost by namespace", [("tollbooth:namespace_idle_cost_per_hour:usd", "{{namespace}}")],
           w=12, unit="currencyUSD", decimals=4, stack=True)],
    [panel("table", "Requests vs usage by namespace", [
        ("tollbooth:namespace_cpu_request:cores", "CPU requested"), ("tollbooth:namespace_cpu_usage:cores", "CPU used"),
        ("tollbooth:namespace_memory_request:bytes / 2^20", "Mem requested MiB"), ("tollbooth:namespace_memory_usage:bytes / 2^20", "Mem used MiB"),
        ("tollbooth:namespace_idle_cost_per_hour:usd", "idle $/h")], w=24, h=9)],
])


def main() -> int:
    out = Path(sys.argv[1] if len(sys.argv) > 1 else "deploy/platform/observability/dashboards")
    out.mkdir(parents=True, exist_ok=True)
    for d in (unit, team, waste):
        path = out / f"{d['uid']}.json"
        path.write_text(json.dumps(d, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")
        print(f"[dashboards] {path} ({len(d['panels'])} panels)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
