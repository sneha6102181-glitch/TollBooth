#!/usr/bin/env bash
# Side-load images into kind as single-platform archives.
# Why not `kind load docker-image`? With Docker's containerd image store, `docker save`
# emits a multi-arch index whose other-platform blobs aren't local, and kind's
# `ctr import --all-platforms` fails with "content digest ... not found".
set -euo pipefail
CLUSTER=${CLUSTER:-tollbooth}
case "$(docker info --format '{{.Architecture}}')" in
  x86_64|amd64) PLATFORM=linux/amd64 ;;
  aarch64|arm64) PLATFORM=linux/arm64 ;;
  *) echo "unsupported arch"; exit 1 ;;
esac
mkdir -p .cache/images
for img in "$@"; do
  docker image inspect "$img" >/dev/null 2>&1 || docker pull --platform "$PLATFORM" "$img"
  tar=".cache/images/$(echo "$img" | tr '/:@' '___').tar"
  id=$(docker image inspect --format '{{.Id}}' "$img")
  # re-export only when the image changed (local :dev builds change every build)
  if [[ ! -f "$tar" || "$(cat "$tar.id" 2>/dev/null)" != "$id" ]]; then
    docker save --platform "$PLATFORM" -o "$tar" "$img"
    echo "$id" > "$tar.id"
  fi
  echo "[kind-load] $img"
  kind load image-archive "$tar" --name "$CLUSTER"
done
