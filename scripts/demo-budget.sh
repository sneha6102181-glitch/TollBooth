#!/usr/bin/env bash
# make demo-budget: the "marketing" team (10,000 tokens/month, soft limit 70%) burns
# through its budget. You see: warning headers past 70%, then HTTP 429 budget_exceeded,
# the Prometheus alerts firing, and the Grafana "Team spend vs budget" dashboard.
set -euo pipefail
cd "$(dirname "$0")/.."
CTX=${CTX:-kind-tollbooth}
GW=${GW:-http://localhost:8080}
PROM=${PROM:-http://localhost:9090}
TEAM=marketing
KEY=$(grep "^$TEAM=" .secrets/api-keys.env | cut -d= -f2)
OUT=.cache/demo-budget
mkdir -p "$OUT"
bold() { printf '\033[1m%s\033[0m\n' "$*"; }

bold "1. Reset $TEAM's month-to-date counter (demo only: the ledger keeps the real history)"
VP=$(cat .secrets/valkey-password)
KEYNAME="tb:{$TEAM}:budget:$(date -u +%Y-%m)"
kubectl --context "$CTX" -n data exec deploy/valkey -- env REDISCLI_AUTH="$VP" \
  valkey-cli SET "$KEYNAME" 0 KEEPTTL >/dev/null
echo "   counter $KEYNAME = 0 of 10000 tokens"

bold "2. Send requests (2 at a time, ~470 tokens each) until the gateway refuses"
# ~400 prompt tokens + up to 64 completion tokens; temperature>0 so the cache can't help
PARA="Write marketing copy for a reusable water bottle. It keeps drinks cold for 24 hours, is made of recycled steel, weighs 300 grams, fits car cup holders, and comes in five colours. "
PROMPT=$(for _ in $(seq 1 9); do printf '%s' "$PARA"; done)
BODY=$(jq -cn --arg p "$PROMPT" '{model:"qwen2.5-0.5b-instruct",temperature:0.8,max_tokens:64,messages:[{role:"user",content:$p}]}')

send() { # $1 = slot
  curl -s -o "$OUT/body.$1" -D "$OUT/hdr.$1" -w '%{http_code}' "$GW/v1/chat/completions" \
    -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d "$BODY" > "$OUT/code.$1" || echo 000 > "$OUT/code.$1"
}
h() { grep -i "^$2:" "$OUT/hdr.$1" 2>/dev/null | cut -d' ' -f2- | tr -d '\r'; }

n=0; refused=0; warned=0; t0=$(date +%s)
while (( n < 80 && refused < 2 )); do
  send a & send b & wait
  for s in a b; do
    n=$((n+1)); code=$(cat "$OUT/code.$s")
    if [[ $code == 200 ]]; then
      line="   #$n 200  committed $(h $s X-Tollbooth-Budget-Committed)/$(h $s X-Tollbooth-Budget-Limit)"
      if [[ -n "$(h $s X-Tollbooth-Budget-Warning)" ]]; then
        line="$line  WARNING header"
        (( warned == 0 )) && line="$line: \"$(h $s X-Tollbooth-Budget-Warning)\""
        warned=1
      fi
      echo "$line"
    elif [[ $code == 429 ]]; then
      refused=$((refused+1))
      echo "   #$n 429  $(jq -r .error.code "$OUT/body.$s")"
      (( refused == 1 )) && echo "        message: $(jq -r .error.message "$OUT/body.$s")"
    else
      echo "   #$n $code $(head -c 200 "$OUT/body.$s")"
    fi
  done
done
echo "   $n requests in $(( $(date +%s) - t0 ))s"

bold "3. Wait for the alerts (Prometheus scrapes every 15s, rules evaluate every 15s)"
for _ in $(seq 1 24); do
  firing=$(curl -s "$PROM/api/v1/alerts" | jq -r --arg t "$TEAM" \
    '[.data.alerts[] | select(.labels.team==$t and .state=="firing") | .labels.alertname] | unique | join(", ")')
  [[ "$firing" == *TollboothBudgetExhausted* && "$firing" == *TollboothBudgetSoftLimit* ]] && break
  sleep 5
done
echo "   firing for $TEAM: ${firing:-none yet (check $PROM/alerts)}"

bold "4. Look at it"
echo "   Grafana:    http://localhost:3000/d/tollbooth-team-spend  (anonymous view; admin password in .secrets/grafana-password)"
echo "   Prometheus: $PROM/alerts"
echo "   Ledger:     kubectl -n data exec statefulset/postgres -- psql -U tollbooth -d tollbooth -c \\"
echo "                 \"select status, count(*), sum(prompt_tokens+completion_tokens) from usage_ledger where team_id='$TEAM' group by 1\""
