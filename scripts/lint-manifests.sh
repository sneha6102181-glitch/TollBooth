#!/usr/bin/env bash
# Render every top-level kustomization and validate it against the Kubernetes API schemas
# (kubeconform, strict: unknown fields fail). CRDs (ServiceMonitor, PrometheusRule,
# ScaledObject, ...) come from the community CRD catalog, pinned to a commit.
set -euo pipefail
cd "$(dirname "$0")/.."
K8S_VERSION=${K8S_VERSION:-1.35.0}
CRD_CATALOG=a156431e79b70bc42c4a280a90abc1d5f1045e69
KUBECONFORM=${KUBECONFORM:-bin/kubeconform}

fail=0
for dir in $(find deploy -name kustomization.yaml -printf '%h\n' | sort); do
  # components included by another kustomization are validated through their parent
  case $dir in deploy/apps/serving/pool-base|deploy/apps/serving/pools/*) continue ;; esac
  out=$(kubectl kustomize "$dir" | "$KUBECONFORM" -strict -summary -kubernetes-version "$K8S_VERSION" \
    -schema-location default \
    -schema-location "https://raw.githubusercontent.com/datreeio/CRDs-catalog/$CRD_CATALOG/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
    2>&1) || fail=1
  echo "$dir: $(tail -1 <<<"$out")"
  grep -v '^Summary' <<<"$out" | sed 's/^/  /' || true
done
exit $fail
