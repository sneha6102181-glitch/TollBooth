#!/usr/bin/env bash
# make demo-scale: the two autoscaling behaviours, on real traffic.
#   1. batch pool scaled to zero -> one request wakes it; the gateway holds the request
#   2. chat pool under 2 req/s -> KEDA adds replicas on in-flight requests per slot
set -euo pipefail
cd "$(dirname "$0")/.."
K="kubectl --context ${CTX:-kind-tollbooth} -n serving"
GW=${GW:-http://localhost:8080}
b() { printf '\033[1m%s\033[0m\n' "$*"; }
replicas() { $K get deploy "llm-$1" -o jsonpath='{.spec.replicas}'; }

b "0. Current replicas: chat=$(replicas chat) batch=$(replicas batch)  (KEDA: chat 1-3, batch 0-1)"
if [[ $(replicas batch) != 0 ]]; then
  echo "   batch is awake (used in the last 3 min); waiting for it to scale to zero (cooldown 180 s)..."
  for _ in $(seq 1 60); do [[ $(replicas batch) == 0 ]] && break; sleep 5; done
  [[ $(replicas batch) == 0 ]] || { echo "   still awake; skipping the cold-start part"; SKIP_COLD=1; }
fi

if [[ -z ${SKIP_COLD:-} ]]; then
  b "1. Scale from zero: one request to the batch model (qwen2.5-1.5b) while the pool has 0 pods"
  KEY=$(grep '^analytics=' .secrets/api-keys.env | cut -d= -f2)
  mkdir -p .cache/demo-scale
  start=$(date +%s%3N)
  code=$(curl -s -o .cache/demo-scale/cold.json -D .cache/demo-scale/cold.headers -w '%{http_code}' \
    "$GW/v1/chat/completions" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
    -d '{"model":"qwen2.5-1.5b-instruct","max_tokens":32,"temperature":0.3,"messages":[{"role":"user","content":"In one sentence: why scale idle GPU or CPU pools to zero?"}]}')
  total=$(( $(date +%s%3N) - start ))
  wait=$(grep -i '^x-tollbooth-upstream-wait:' .cache/demo-scale/cold.headers | awk '{print $2}' | tr -d '\r')
  echo "   HTTP $code in $(awk "BEGIN{printf \"%.1f\", $total/1000}") s; waited for the pool: ${wait:-0s} (X-Tollbooth-Upstream-Wait)"
  echo "   answer: $(jq -r '.choices[0].message.content' .cache/demo-scale/cold.json | head -c 160)"
  echo "   batch replicas now: $(replicas batch). It returns to 0 after 3 min without requests."
fi

b "2. Load the chat pool: 2 req/s (one replica completes ~1.2 req/s) for 2 min"
RATE=2 HOLD=${HOLD:-2m} LABEL=demo-scale scripts/load-test.sh 2>&1 | grep -v 'level=warning'

b "3. Watch it scale back down"
echo "   chat: back to 1 replica ~2 min after load stops, then one pod per minute"
echo "   batch: to 0 three minutes after the last request"
echo "   kubectl --context ${CTX:-kind-tollbooth} -n serving get hpa,deploy -w"
echo "   Grafana: http://localhost:3000/d/tollbooth-unit-economics  (Replicas, Queue depth & in-flight, Cold-start wait)"
