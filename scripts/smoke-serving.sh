#!/usr/bin/env bash
# Phase-1 smoke test: each pool answers an OpenAI-style chat request and exposes metrics.
set -euo pipefail
CTX=${CTX:-kind-tollbooth}
check_pool() {
  local pool=$1 port=$2 model=$3
  if [[ $(kubectl --context "$CTX" -n serving get deploy "llm-$pool" -o jsonpath='{.spec.replicas}') == 0 ]]; then
    echo "== pool: $pool"
    echo "  scaled to zero by KEDA (no demand); woken through the gateway in smoke-gateway"
    return
  fi
  kubectl --context "$CTX" -n serving port-forward "svc/llm-$pool" "$port:8080" >/dev/null 2>&1 &
  local pf=$!
  # shellcheck disable=SC2064  # expand $pf now: it is local to this call
  trap "kill $pf 2>/dev/null || true" RETURN
  for _ in $(seq 1 30); do curl -sf "localhost:$port/health" >/dev/null && break; sleep 1; done

  echo "== pool: $pool"
  curl -sf "localhost:$port/v1/models" | jq -r '"  models: " + ([.data[].id] | join(","))'
  local resp
  resp=$(curl -sf "localhost:$port/v1/chat/completions" -H 'Content-Type: application/json' -d "{
    \"model\": \"$model\", \"temperature\": 0, \"max_tokens\": 48,
    \"messages\": [{\"role\": \"user\", \"content\": \"In one sentence: what does a Kubernetes HPA do?\"}]}")
  echo "$resp" | jq -r '"  reply: " + (.choices[0].message.content | gsub("\n"; " "))'
  echo "$resp" | jq -r '"  usage: prompt=\(.usage.prompt_tokens) completion=\(.usage.completion_tokens)"'
  echo "$resp" | jq -r '"  timings: prompt_eval=\(.timings.prompt_per_second|floor) tok/s, generation=\(.timings.predicted_per_second|floor) tok/s"'
  local m
  m=$(curl -sf "localhost:$port/metrics" | grep -E '^llamacpp:(prompt_tokens_total|tokens_predicted_total|requests_processing|requests_deferred) ' | tr '\n' ' ')
  echo "  metrics: $m"
}
check_pool chat  18081 qwen2.5-0.5b-instruct
check_pool batch 18082 qwen2.5-1.5b-instruct
echo "smoke: OK"
