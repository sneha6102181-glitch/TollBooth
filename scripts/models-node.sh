#!/usr/bin/env bash
# Copy the GGUF weights from the host share (/models-src, Docker Desktop 9p) to /models on
# the kind node's own disk, where the models PV points. Skips files already copied
# (same size). Model loads then read local ext4 instead of the Windows share. ADR-0003.
set -euo pipefail
NODE=${1:-tollbooth-control-plane}
docker exec "$NODE" sh -c '
  set -e
  mkdir -p /models && chmod 755 /models
  for src in /models-src/*.gguf; do
    dst=/models/$(basename "$src")
    if [ -f "$dst" ] && [ "$(stat -c%s "$src")" = "$(stat -c%s "$dst")" ]; then continue; fi
    start=$(date +%s); cp "$src" "$dst.tmp" && mv "$dst.tmp" "$dst" && chmod 644 "$dst"
    echo "[models-node] copied $(basename "$src") in $(( $(date +%s) - start ))s"
  done
  echo "[models-node] /models on node: $(du -sh /models | cut -f1)"'
