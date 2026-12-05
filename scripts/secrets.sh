#!/usr/bin/env bash
# Generates local dev secrets once (.secrets/, gitignored) and applies them as
# Kubernetes Secrets. Phase 5 replaces the apply step with Sealed Secrets in git.
set -euo pipefail
cd "$(dirname "$0")/.."
CTX=${CTX:-kind-tollbooth}
K="kubectl --context $CTX"
mkdir -p .secrets
rand() { head -c 64 /dev/urandom | od -An -tx1 | tr -d ' \n' | head -c "$1"; }

[[ -f .secrets/postgres-password ]] || rand 32 > .secrets/postgres-password
[[ -f .secrets/valkey-password ]]   || rand 32 > .secrets/valkey-password
if [[ ! -f .secrets/api-keys.env ]]; then
  # one key per team in deploy/apps/gateway/teams.yaml: tb_<team>_<32 hex>
  for t in $(grep -E '^  - id:' deploy/apps/gateway/teams.yaml | awk '{print $3}'); do
    echo "$t=tb_${t//-/_}_$(rand 32)"
  done > .secrets/api-keys.env
  echo "[secrets] generated API keys in .secrets/api-keys.env"
fi
PGPW=$(cat .secrets/postgres-password); VKPW=$(cat .secrets/valkey-password)

for ns in data gateway; do
  $K create namespace "$ns" --dry-run=client -o yaml | $K apply -f - >/dev/null
done
apply() { $K "$@" --dry-run=client -o yaml | $K apply -f - >/dev/null; }
apply -n data create secret generic postgres-credentials --from-literal=username=tollbooth --from-literal=password="$PGPW"
apply -n data create secret generic valkey-credentials --from-literal=password="$VKPW"
apply -n gateway create secret generic gateway-backends \
  --from-literal=DATABASE_URL="postgres://tollbooth:${PGPW}@postgres.data.svc:5432/tollbooth?sslmode=disable" \
  --from-literal=REDIS_PASSWORD="$VKPW"
apply -n gateway create secret generic api-keys --from-file=api-keys.env=.secrets/api-keys.env
echo "[secrets] applied"
