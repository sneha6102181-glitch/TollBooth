#!/usr/bin/env bash
# Install the Sealed Secrets controller with a sealing key that survives `make down`.
#
# A fresh cluster would otherwise generate a new key pair, and the SealedSecrets committed
# in git (encrypted for the old key) could no longer be decrypted. So:
#   - if .secrets/sealing-keys.json exists, its keys go into the cluster BEFORE the
#     controller starts, and the controller uses them;
#   - after install, every sealing key in the cluster is backed up to that file (the
#     controller adds a key every 30 days; old ones stay valid for old SealedSecrets).
# .secrets/ is gitignored: the private keys never leave the laptop.
set -euo pipefail
cd "$(dirname "$0")/.."
CTX=${CTX:-kind-tollbooth}
K="kubectl --context $CTX"
NS=sealed-secrets
VERSION=${SEALED_SECRETS_VERSION:?}
BACKUP=.secrets/sealing-keys.json
LABEL=sealedsecrets.bitnami.com/sealed-secrets-key
mkdir -p .secrets

$K create namespace $NS --dry-run=client -o yaml | $K apply -f - >/dev/null
$K label namespace $NS --overwrite pod-security.kubernetes.io/enforce=restricted \
  tollbooth.dev/cost-center=platform-secrets >/dev/null

if [[ -f $BACKUP ]]; then
  $K apply -f "$BACKUP" >/dev/null
  echo "[sealed-secrets] restored $(jq '.items | length' "$BACKUP") sealing key(s) from $BACKUP"
fi

helm --kube-context "$CTX" upgrade --install sealed-secrets sealed-secrets/sealed-secrets \
  --version "$VERSION" -n $NS -f deploy/platform/sealed-secrets/values.yaml --wait --timeout 3m >/dev/null

# The controller creates its first key at startup if none was restored.
for _ in $(seq 1 30); do [[ -n $($K -n $NS get secret -l $LABEL -o name) ]] && break; sleep 1; done
umask 077
$K -n $NS get secret -l $LABEL -o json | jq '{apiVersion: "v1", kind: "List",
  items: [.items[] | {apiVersion, kind, type, data,
    metadata: {name: .metadata.name, namespace: .metadata.namespace, labels: .metadata.labels}}]}' > "$BACKUP.tmp"
mv "$BACKUP.tmp" "$BACKUP"
echo "[sealed-secrets] controller ready; $(jq '.items | length' "$BACKUP") sealing key(s) backed up to $BACKUP"
