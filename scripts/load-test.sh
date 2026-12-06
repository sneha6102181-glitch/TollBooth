#!/usr/bin/env bash
# Load the chat pool through the gateway with k6 and record what the autoscaler did.
#
#   RATE=3 HOLD=3m scripts/load-test.sh            # KEDA scales chat 1 -> 3
#   FIXED=1 RATE=3 HOLD=3m scripts/load-test.sh    # same load, chat pinned at 1 replica
#
# FIXED=n uses KEDA's paused-replicas annotation (the documented way to hold a
# ScaledObject at n replicas) and removes it afterwards.
# Output: .cache/loadtest/<label>/{k6.json,timeline.csv,summary.txt}
set -euo pipefail
cd "$(dirname "$0")/.."
K="kubectl --context ${CTX:-kind-tollbooth}"
PROM=${PROM:-http://localhost:9090}
RATE=${RATE:-3} HOLD=${HOLD:-3m} FIXED=${FIXED:-}
LABEL=${LABEL:-$([[ -n $FIXED ]] && echo "fixed-$FIXED" || echo autoscaled)-rate$RATE}
OUT=.cache/loadtest/$LABEL; mkdir -p "$OUT"
KEY=$(grep '^loadtest=' .secrets/api-keys.env | cut -d= -f2)

q() { curl -s "$PROM/api/v1/query" --data-urlencode "query=$1" | jq -r '.data.result[0].value[1] // "0"'; }

unpause() { $K -n serving annotate scaledobject llm-chat autoscaling.keda.sh/paused-replicas- >/dev/null 2>&1 || true; }
if [[ -n $FIXED ]]; then
  trap unpause EXIT
  $K -n serving annotate scaledobject llm-chat --overwrite autoscaling.keda.sh/paused-replicas="$FIXED" >/dev/null
  for _ in $(seq 1 60); do
    [[ $($K -n serving get deploy llm-chat -o jsonpath='{.status.readyReplicas}') == "$FIXED" &&
       $($K -n serving get deploy llm-chat -o jsonpath='{.spec.replicas}') == "$FIXED" ]] && break
    sleep 3
  done
fi
echo "[load-test] $LABEL: $RATE req/s for $HOLD (after a 30 s ramp), chat replicas: ${FIXED:-autoscaled 1-3}"

# Timeline: every 5 s, replicas wanted/ready, gateway in-flight (= the KEDA signal),
# requests queued in the gateway, requests queued inside llama.cpp (total, worst pod).
echo "t_s,chat_desired,chat_ready,chat_inflight,gateway_queued,llama_queued,max_llama_queue_one_pod,batch_desired" > "$OUT/timeline.csv"
(
  start=$(date +%s)
  while sleep 5; do
    d=$($K -n serving get deploy llm-chat -o jsonpath='{.spec.replicas}')
    r=$($K -n serving get deploy llm-chat -o jsonpath='{.status.readyReplicas}')
    b=$($K -n serving get deploy llm-batch -o jsonpath='{.spec.replicas}')
    i=$(q 'sum(tollbooth_upstream_inflight_requests{pool="chat"})')
    w=$(q 'sum(llamacpp:requests_deferred{pool="chat"})')
    m=$(q 'max(llamacpp:requests_deferred{pool="chat"})')
    g=$(q 'sum(tollbooth_gateway_queued_requests{pool="chat"})')
    echo "$(( $(date +%s) - start )),$d,${r:-0},$i,$g,$w,$m,$b" >> "$OUT/timeline.csv"
  done
) & TL=$!
trap 'kill $TL 2>/dev/null || true; [[ -n $FIXED ]] && unpause' EXIT

T0=$(date +%s)
k6 run -q -e KEY="$KEY" -e RATE="$RATE" -e HOLD="$HOLD" -e OUT="$OUT/k6.json" loadtest/chat.js \
  | tee "$OUT/summary.txt" | grep '^\[k6\]' || true
DUR=$(( $(date +%s) - T0 ))
kill $TL 2>/dev/null || true

# How evenly the gateway spread load over the chat replicas during the run.
echo "[load-test] completion tokens per chat pod during the run:" | tee -a "$OUT/summary.txt"
curl -s "$PROM/api/v1/query" --data-urlencode \
  "query=sum by (pod) (increase(llamacpp:tokens_predicted_total{pool=\"chat\"}[${DUR}s]))" |
  jq -r '.data.result[] | "  \(.metric.pod)  \(.value[1] | tonumber | round)"' | tee -a "$OUT/summary.txt"
echo "[load-test] replica timeline (every 15 s):" | tee -a "$OUT/summary.txt"
awk -F, 'NR==1 || (NR-2)%3==0 {printf "  %5s %12s %10s %13s %14s %12s %23s\n",$1,$2,$3,$4,$5,$6,$7}' "$OUT/timeline.csv" | tee -a "$OUT/summary.txt"
echo "[load-test] results in $OUT"
