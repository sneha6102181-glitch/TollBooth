#!/usr/bin/env bash
# Keep the Sealed Secrets key across `make down` / `make up`.
#
#   scripts/sealed-secrets.sh restore   before Argo CD installs the controller
#   scripts/sealed-secrets.sh backup    once the controller runs
#
# A fresh cluster would otherwise get a new key pair, and the SealedSecrets committed in
# git (encrypted for the old key) could no longer be decrypted. The controller uses keys
# that already exist in its namespace when it starts, so `restore` puts the backed-up
# keys there first. `backup` saves every key (the controller adds one every 30 days; old
# ones stay valid for old SealedSecrets). .secrets/ is gitignored: the private keys are
# never committed. The weekly CI cluster gets a copy from the SEALING_KEYS repository
# secret (.github/workflows/weekly-report.yml); refresh it after the key rotates:
#   base64 -w0 .secrets/sealing-keys.json | gh secret set SEALING_KEYS
set -euo pipefail
cd "$(dirname "$0")/.."
CTX=${CTX:-kind-tollbooth}
K="kubectl --context $CTX"
NS=sealed-secrets
BACKUP=.secrets/sealing-keys.json
LABEL=sealedsecrets.bitnami.com/sealed-secrets-key
mkdir -p .secrets

case ${1:-} in
  restore)
    $K create namespace $NS --dry-run=client -o yaml | $K apply -f - >/dev/null
    if [[ -f $BACKUP ]]; then
      $K apply -f "$BACKUP" >/dev/null
      echo "[sealed-secrets] restored $(jq '.items | length' "$BACKUP") sealing key(s) from $BACKUP"
    else
      echo "[sealed-secrets] no $BACKUP: the controller will create a new key; run make secrets to re-seal"
    fi ;;
  backup)
    for _ in $(seq 1 120); do [[ -n $($K -n $NS get secret -l $LABEL -o name 2>/dev/null) ]] && break; sleep 2; done
    umask 077
    $K -n $NS get secret -l $LABEL -o json | jq '{apiVersion: "v1", kind: "List",
      items: [.items[] | {apiVersion, kind, type, data,
        metadata: {name: .metadata.name, namespace: .metadata.namespace, labels: .metadata.labels}}]}' > "$BACKUP.tmp"
    [[ $(jq '.items | length' "$BACKUP.tmp") -gt 0 ]] || { rm -f "$BACKUP.tmp"; echo "[sealed-secrets] no keys found to back up" >&2; exit 1; }
    mv "$BACKUP.tmp" "$BACKUP"
    echo "[sealed-secrets] $(jq '.items | length' "$BACKUP") sealing key(s) backed up to $BACKUP" ;;
  *) echo "usage: $0 restore|backup" >&2; exit 2 ;;
esac
