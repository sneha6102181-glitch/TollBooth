#!/usr/bin/env bash
# Wait until Argo CD has synced every Application and all are Healthy, printing each
# status change. Fails after TIMEOUT seconds and lists what is still not ready.
set -euo pipefail
CTX=${CTX:-kind-tollbooth}
K="kubectl --context $CTX"
TIMEOUT=${TIMEOUT:-1500}
start=$(date +%s); last=""
while :; do
  table=$($K -n argocd get applications -o json 2>/dev/null | jq -r '.items[]
    | [(.metadata.annotations["argocd.argoproj.io/sync-wave"] // "-"), .metadata.name,
       (.status.sync.status // "Unknown"), (.status.health.status // "Unknown")] | @tsv' | sort -n -k1,1 || true)
  if [[ $table != "$last" ]]; then
    echo "[argocd] t+$(( $(date +%s) - start ))s"
    awk -F'\t' '{printf "  wave %-3s %-22s %-10s %s\n", $1, $2, $3, $4}' <<<"$table"
    last=$table
  fi
  total=$(grep -c . <<<"$table" || true)
  ready=$(awk -F'\t' '$3=="Synced" && $4=="Healthy"' <<<"$table" | grep -c . || true)
  # root + 12 children
  if [[ $total -ge 13 && $ready == "$total" ]]; then
    echo "[argocd] all $total Applications Synced and Healthy in $(( $(date +%s) - start ))s"; exit 0
  fi
  if (( $(date +%s) - start > TIMEOUT )); then
    echo "[argocd] timed out after ${TIMEOUT}s; not ready:" >&2
    awk -F'\t' '!($3=="Synced" && $4=="Healthy") {print "  " $2 ": " $3 "/" $4}' <<<"$table" >&2
    exit 1
  fi
  sleep 5
done
