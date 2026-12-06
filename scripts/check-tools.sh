#!/usr/bin/env bash
# Verifies prerequisites and that Docker has enough memory for the full stack.
set -uo pipefail
missing=0
need() { if command -v "$1" >/dev/null 2>&1; then printf "  %-10s ok\n" "$1"; else printf "  %-10s MISSING (%s)\n" "$1" "$2"; missing=1; fi; }
echo "Required:"
need docker    "Docker Desktop / Docker Engine"
need kind      "https://kind.sigs.k8s.io"
need kubectl   "https://kubernetes.io/docs/tasks/tools/"
need helm      "https://helm.sh"
need terraform "https://developer.hashicorp.com/terraform/install"
need go        "https://go.dev/dl"
need uv        "https://docs.astral.sh/uv/"
need k6        "https://grafana.com/docs/k6/latest/set-up/install-k6/"
need jq        "https://jqlang.org"
need curl      "curl"
if ! docker info >/dev/null 2>&1; then echo "  docker daemon NOT running"; exit 1; fi
mem=$(docker info --format '{{.MemTotal}}')
gib=$(( mem / 1024 / 1024 / 1024 ))
echo "Docker memory: ${gib} GiB, CPUs: $(docker info --format '{{.NCPU}}')"
if (( gib < 8 )); then echo "  WARNING: give Docker >= 9 GiB (see docs/requirements.md)"; fi
exit $missing
