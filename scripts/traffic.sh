#!/usr/bin/env bash
# Background traffic generator: a few teams with different habits, so the cost
# dashboards have something to show. Usage: scripts/traffic.sh [seconds]
# (Load testing proper is k6, phase 4.)
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1   # no set -e here: one failed request must not stop the traffic
GW=${GW:-http://localhost:8080}
DUR=${1:-180}
key() { grep "^$1=" .secrets/api-keys.env | cut -d= -f2; }
end=$(( $(date +%s) + DUR ))

call() { # team model temperature max_tokens prompt
  curl -s -o /dev/null -w '%{http_code}\n' "$GW/v1/chat/completions" -H "Authorization: Bearer $(key "$1")" \
    -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg m "$2" --argjson t "$3" --argjson n "$4" --arg p "$5" \
          '{model:$m,temperature:$t,max_tokens:$n,messages:[{role:"user",content:$p}]}')"
}

# search: short deterministic lookups from a small set of queries -> high cache hit rate
search() { local qs=("What is a vector index?" "Define BM25." "What is semantic search?" "Explain reranking." "What is recall@10?")
  while (( $(date +%s) < end )); do call search qwen2.5-0.5b-instruct 0 48 "${qs[RANDOM % 5]}"; sleep 1; done; }
# support-bot: unique conversational replies, never cacheable
support() { while (( $(date +%s) < end )); do
  call support-bot qwen2.5-0.5b-instruct 0.7 96 "Customer #$RANDOM says their order is late. Write a short apologetic reply."; sleep 2; done; }
# analytics: occasional long summaries on the bigger batch model
analytics() { while (( $(date +%s) < end )); do
  call analytics qwen2.5-1.5b-instruct 0.2 128 "Summarise in three bullets: weekly active users rose 4%, churn fell 0.5 points, support tickets rose 12% after the pricing change."; sleep 8; done; }

# BATCH=0 leaves out the analytics team: the weekly CI run has 4 vCPU, too few to wake
# the batch pool (3 vCPU request) next to everything else.
teams="search support"; [[ ${BATCH:-1} == 0 ]] || teams+=" analytics"
mkdir -p .cache
for f in $teams; do "$f" > ".cache/traffic-$f.log" & done
wait
for f in $teams; do echo "$f: $(sort ".cache/traffic-$f.log" | uniq -c | tr '\n' ' ')"; done
