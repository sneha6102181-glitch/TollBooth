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
# one key per team in deploy/apps/gateway/teams.yaml: tb_<team>_<32 hex>. Existing keys
# are kept; teams added later get a key appended.
touch .secrets/api-keys.env
for t in $(grep -E '^  - id:' deploy/apps/gateway/teams.yaml | awk '{print $3}'); do
  if ! grep -q "^$t=" .secrets/api-keys.env; then
    echo "$t=tb_${t//-/_}_$(rand 32)" >> .secrets/api-keys.env
    echo "[secrets] generated API key for team $t in .secrets/api-keys.env"
  fi
done
[[ -f .secrets/grafana-password ]] || rand 20 > .secrets/grafana-password
PGPW=$(cat .secrets/postgres-password); VKPW=$(cat .secrets/valkey-password)

for ns in data gateway monitoring; do
  $K create namespace "$ns" --dry-run=client -o yaml | $K apply -f - >/dev/null
done
# monitoring runs third-party charts that don't all meet "restricted"; enforce baseline, warn on restricted
$K label namespace monitoring --overwrite pod-security.kubernetes.io/enforce=baseline \
  pod-security.kubernetes.io/warn=restricted tollbooth.dev/cost-center=platform-observability >/dev/null
apply() { $K "$@" --dry-run=client -o yaml | $K apply -f - >/dev/null; }
apply -n data create secret generic postgres-credentials --from-literal=username=tollbooth --from-literal=password="$PGPW"
apply -n data create secret generic valkey-credentials --from-literal=password="$VKPW"
apply -n gateway create secret generic gateway-backends \
  --from-literal=DATABASE_URL="postgres://tollbooth:${PGPW}@postgres.data.svc:5432/tollbooth?sslmode=disable" \
  --from-literal=REDIS_PASSWORD="$VKPW"
apply -n gateway create secret generic api-keys --from-file=api-keys.env=.secrets/api-keys.env
apply -n monitoring create secret generic grafana-admin --from-literal=admin-user=admin \
  --from-literal=admin-password="$(cat .secrets/grafana-password)"
echo "[secrets] applied"
