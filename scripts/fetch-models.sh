#!/usr/bin/env bash
# Downloads the GGUF models into .cache/models (mounted into the kind node at /models).
# Models are cached on the host so `make down && make up` never re-downloads them.
# Checksums are pinned in config/models.sha256 (trust-on-first-use, then verified every run).
set -euo pipefail
cd "$(dirname "$0")/.."
DEST=.cache/models
SUMS=config/models.sha256
mkdir -p "$DEST"

declare -A MODELS=(
  [qwen2.5-0.5b-instruct-q4_k_m.gguf]="https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct-GGUF/resolve/main/qwen2.5-0.5b-instruct-q4_k_m.gguf"
  [qwen2.5-1.5b-instruct-q4_k_m.gguf]="https://huggingface.co/Qwen/Qwen2.5-1.5B-Instruct-GGUF/resolve/main/qwen2.5-1.5b-instruct-q4_k_m.gguf"
)

for f in "${!MODELS[@]}"; do
  if [[ -f "$DEST/$f" ]] && grep -Eq "[ *]$f$" "$SUMS" 2>/dev/null; then
    echo "[models] $f present"
  else
    echo "[models] downloading $f"
    curl -fsSL --retry 3 -C - -o "$DEST/$f.part" "${MODELS[$f]}"
    mv "$DEST/$f.part" "$DEST/$f"
  fi
done

if [[ -f "$SUMS" ]]; then
  (cd "$DEST" && sha256sum -c "../../$SUMS")
else
  (cd "$DEST" && sha256sum *.gguf) > "$SUMS"
  echo "[models] pinned checksums in $SUMS"
fi
