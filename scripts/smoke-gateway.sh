#!/usr/bin/env bash
# End-to-end gateway checks through http://localhost:8080 against the real models.
set -euo pipefail
cd "$(dirname "$0")/.."
CTX=${CTX:-kind-tollbooth}
GW=${GW:-http://localhost:8080}
key() { grep "^$1=" .secrets/api-keys.env | cut -d= -f2; }
SEARCH=$(key search)
fail() { echo "  FAIL: $*"; exit 1; }
pass() { echo "  ok   $*"; }

# status code + headers + body of a chat request: post <key> <json>
post() {
  curl -s -D /tmp/tb-h -o /tmp/tb-b -w '%{http_code}' "$GW/v1/chat/completions" \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' -d "$2"
}
hdr() { grep -i "^$1:" /tmp/tb-h | cut -d' ' -f2- | tr -d '\r'; }

echo "== gateway ($GW)"
[[ $(curl -s -o /dev/null -w '%{http_code}' "$GW/v1/models") == 401 ]] && pass "no key -> 401" || fail "no key"
[[ $(post wrong-key '{}') == 401 ]] && pass "bad key -> 401" || fail "bad key"

nonce=$RANDOM$RANDOM
body='{"model":"qwen2.5-0.5b-instruct","temperature":0,"max_tokens":24,"messages":[{"role":"user","content":"Name one planet. ('$nonce')"}]}'
code=$(post "$SEARCH" "$body"); [[ $code == 200 ]] || fail "chat -> $code $(cat /tmp/tb-b)"
pass "chat -> 200, cache=$(hdr X-Tollbooth-Cache), budget committed=$(hdr X-Tollbooth-Budget-Committed)/$(hdr X-Tollbooth-Budget-Limit), usage=$(jq -c .usage /tmp/tb-b)"
t0=$(date +%s%N); post "$SEARCH" "$body" >/dev/null; t1=$(date +%s%N)
[[ $(hdr X-Tollbooth-Cache) == HIT ]] && pass "identical temperature=0 request -> cache HIT in $(( (t1-t0)/1000000 )) ms" || fail "expected HIT"

out=$(curl -sN "$GW/v1/chat/completions" -H "Authorization: Bearer $SEARCH" -H 'Content-Type: application/json' \
  -d '{"model":"qwen2.5-0.5b-instruct","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"Count to five."}]}')
chunks=$(grep -c '^data: {' <<<"$out" || true)
grep -q '"usage"' <<<"$out" && fail "usage chunk leaked to client that did not ask for it"
grep -q '\[DONE\]' <<<"$out" && pass "streaming -> $chunks chunks + [DONE], usage chunk withheld" || fail "stream"

code=$(post "$SEARCH" '{"model":"qwen2.5-1.5b-instruct","messages":[{"role":"user","content":"hi"}]}')
[[ $code == 403 ]] && pass "search -> batch model -> 403 $(jq -r .error.code /tmp/tb-b)" || fail "policy $code"
before=$(kubectl --context "$CTX" -n serving get deploy llm-batch -o jsonpath='{.spec.replicas}')
t0=$(date +%s)
code=$(post "$(key analytics)" '{"model":"qwen2.5-1.5b-instruct","max_tokens":16,"messages":[{"role":"user","content":"Say hi."}]}')
[[ $code == 200 ]] || fail "analytics -> batch model -> $code $(cat /tmp/tb-b)"
pass "analytics -> batch model -> 200 in $(( $(date +%s) - t0 ))s (pool had $before replicas; waited $(hdr X-Tollbooth-Upstream-Wait || true))"
code=$(post "$SEARCH" '{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}')
[[ $code == 404 ]] && pass "unknown model -> 404" || fail "unknown model $code"
code=$(post "$SEARCH" '{"model":"qwen2.5-0.5b-instruct","max_tokens":99999,"messages":[{"role":"user","content":"hi"}]}')
[[ $code == 400 ]] && pass "max_tokens over cap -> 400" || fail "cap $code"

# metrics (cluster-internal service)
kubectl --context "$CTX" -n gateway port-forward svc/gateway-metrics 19090:9090 >/dev/null 2>&1 & pf=$!
trap 'kill $pf 2>/dev/null || true' EXIT
for _ in $(seq 1 20); do curl -sf localhost:19090/metrics >/dev/null && break; sleep 0.5; done
echo "== metrics (one replica's view)"
curl -s localhost:19090/metrics | grep -E '^tollbooth_(requests_total|tokens_total|cache_saved_tokens_total|rejections_total|budget_limit_tokens)\{' | sed 's/^/  /' | head -20

echo "== ledger (Postgres, written async)"
sleep 2
kubectl --context "$CTX" -n data exec statefulset/postgres -- psql -U tollbooth -d tollbooth -c \
  "SELECT team_id, model, count(*) AS requests, sum(prompt_tokens+completion_tokens) FILTER (WHERE NOT cached) AS billed_tokens, count(*) FILTER (WHERE cached) AS cache_hits FROM usage_ledger GROUP BY 1,2 ORDER BY 1,2"
echo "gateway smoke: OK"
