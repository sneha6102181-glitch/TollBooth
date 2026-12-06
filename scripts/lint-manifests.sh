#!/usr/bin/env bash
# Render every top-level kustomization and validate it against the Kubernetes API schemas
# (kubeconform, strict: unknown fields fail). CRDs (ServiceMonitor, PrometheusRule,
# ScaledObject, ...) come from the community CRD catalog, pinned to a commit.
set -euo pipefail
cd "$(dirname "$0")/.."
K8S_VERSION=${K8S_VERSION:-1.37.0}   # the kind node's version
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
  # A namespaced resource without metadata.namespace lands in whatever namespace kubectl
  # (or Argo CD) defaults to; it happened with a NetworkPolicy that silently went to
  # "default". kustomize output puts metadata fields at two spaces of indentation.
  missing=$(kubectl kustomize "$dir" | awk '
    function check() { if (kind != "" && !ns && kind !~ /^(Namespace|PersistentVolume|ClusterRole|ClusterRoleBinding|CustomResourceDefinition|StorageClass|PriorityClass|ValidatingAdmissionPolicy|ValidatingAdmissionPolicyBinding)$/) print kind "/" name }
    /^---/ { check(); kind = ""; name = ""; ns = 0; inmeta = 0; next }
    /^kind: / { kind = $2 }
    /^metadata:/ { inmeta = 1; next }
    /^[^ ]/ { inmeta = 0 }
    inmeta && /^  name: / { name = $2 }
    inmeta && /^  namespace: / { ns = 1 }
    END { check() }')
  if [[ -n $missing ]]; then fail=1; echo "  no metadata.namespace: $missing"; fi
done

# Argo CD Applications: plain files, not a kustomization
out=$("$KUBECONFORM" -strict -summary \
  -schema-location "https://raw.githubusercontent.com/datreeio/CRDs-catalog/$CRD_CATALOG/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
  deploy/argocd/root.yaml deploy/argocd/apps/*.yaml 2>&1) || fail=1
echo "deploy/argocd: $(tail -1 <<<"$out")"
grep -v '^Summary' <<<"$out" | sed 's/^/  /' || true
exit $fail
