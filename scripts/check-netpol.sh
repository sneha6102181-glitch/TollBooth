#!/usr/bin/env bash
# Probe the NetworkPolicies from inside the real pods: every allowed flow must connect and
# every denied one must time out. Exits non-zero on any mismatch.
#
# The probes run in ephemeral debug containers, which share the pod's network namespace
# and therefore its policies. (A look-alike pod with the same labels would also be picked
# up by the Service and receive real traffic.) Ephemeral containers stay listed in the
# pod spec until the pod is replaced; they are stopped and use no resources.
set -euo pipefail
CTX=${CTX:-kind-tollbooth}
K="kubectl --context $CTX"
SC=$(mktemp); trap 'rm -f "$SC"' EXIT
echo '{"securityContext":{"runAsUser":65534,"runAsNonRoot":true,"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"seccompProfile":{"type":"RuntimeDefault"}}}' > "$SC"

ip() { $K -n "$1" get pod "$2" -o jsonpath='{.status.podIP}'; }
first() { $K -n "$1" get pod -l "$2" --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}'; }
GW=$(first gateway app.kubernetes.io/name=gateway)
LL=$(first serving tollbooth.dev/pool=chat)
VK=$(first data app.kubernetes.io/name=valkey)
GWIP=$(ip gateway "$GW"); LLIP=$(ip serving "$LL"); PGIP=$(ip data postgres-0); VKIP=$(ip data "$VK")

# each check: "<expect open|blocked> <label> <host> <port>"
script() {
  local s="true"
  for c in "$@"; do
    read -r want label host port <<<"$c"
    s+="; if nc -w 3 $host $port </dev/null >/dev/null 2>&1; then got=open; else got=blocked; fi"
    s+="; [ \$got = $want ] && echo \"  ok    $label: \$got\" || echo \"  FAIL  $label: \$got, want $want\""
  done
  echo "$s"
}
# Results are read from the container's logs once it has finished, not from an attached
# stream: attaching (kubectl debug -i / run -i) can miss output printed before it connects.
wait_logs() { local ns=$1 pod=$2 jsonpath=$3 c=${4:-}
  for _ in $(seq 1 90); do [[ -n $($K -n "$ns" get pod "$pod" -o jsonpath="$jsonpath") ]] && break; sleep 1; done
  $K -n "$ns" logs "$pod" ${c:+-c "$c"} | grep -E '^  (ok|FAIL)' || echo "  FAIL  no results from $ns/$pod${c:+ ($c)}"; }
debug() { local ns=$1 pod=$2 c="netpol-$RANDOM$RANDOM"; shift 2
  $K debug -n "$ns" "$pod" --image=busybox:1.37 --profile=restricted --custom="$SC" --container="$c" --quiet \
    -- sh -c "$(script "$@")" >/dev/null
  wait_logs "$ns" "$pod" "{.status.ephemeralContainerStatuses[?(@.name==\"$c\")].state.terminated.reason}" "$c"; }

out=$(
  echo "from the gateway ($GW)"
  debug gateway "$GW" \
    "open postgres:5432 $PGIP 5432" "open valkey:6379 $VKIP 6379" "open llama-server:8080 $LLIP 8080" \
    "open kube-dns:53 kube-dns.kube-system.svc.cluster.local 53" "open api-server(VIP):443 10.96.0.1 443" \
    "blocked internet(1.1.1.1):443 1.1.1.1 443" "blocked llama-server:8081 $LLIP 8081"
  echo "from a model server ($LL)"
  debug serving "$LL" \
    "blocked postgres:5432 $PGIP 5432" "blocked valkey:6379 $VKIP 6379" "blocked gateway:8080 $GWIP 8080" \
    "blocked api-server(VIP):443 10.96.0.1 443" "blocked internet(1.1.1.1):443 1.1.1.1 443"
  echo "from an unrelated pod (default namespace)"
  probe="netpol-probe-$RANDOM"
  $K -n default run "$probe" --restart=Never --image=busybox:1.37 -- sh -c "$(script \
    "open gateway-api:8080 $GWIP 8080" "blocked gateway-metrics:9090 $GWIP 9090" \
    "blocked llama-server:8080 $LLIP 8080" "blocked postgres:5432 $PGIP 5432" "blocked valkey:6379 $VKIP 6379")" >/dev/null
  wait_logs default "$probe" '{.status.containerStatuses[0].state.terminated.reason}'
  $K -n default delete pod "$probe" --wait=false >/dev/null
)
echo "$out"
n=$(grep -c '^  ok' <<<"$out" || true); f=$(grep -c '^  FAIL' <<<"$out" || true)
echo "netpol-check: $n ok, $f failed (of 17)"
[[ $n == 17 && $f == 0 ]]
