#!/usr/bin/env bash
# Usage: gen-context.sh <s1|s2|s3|s4> <output-dir>
# Deterministically generates the build context for a scenario (same bytes on every host).
# Also copies the scenario's Dockerfile into the context.
set -euo pipefail
scn="${1:?scenario}"; out="${2:?output dir}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
rm -rf "$out"; mkdir -p "$out"

# Deterministic pseudo-random byte stream: AES-128-CTR over zeros with a fixed key/iv.
stream() { head -c "$1" /dev/zero | openssl enc -aes-128-ctr -K 00112233445566778899aabbccddeeff -iv 000102030405060708090a0b0c0d0e0f; }

case "$scn" in
  s1) # add one small file
    printf 'hello containerfile\n' > "$out/hello.txt" ;;
  s2) # ~50MB in 5000 files (10 KiB each) across 50 directories (incompressible data)
    mkdir -p "$out/app" "$out/.tmp-split"
    stream $((5000 * 10240)) | split -b 10240 -d -a 4 - "$out/.tmp-split/f"
    i=0
    for f in "$out"/.tmp-split/f*; do
      d="$out/app/dir$(printf '%02d' $((i % 50)))"
      mkdir -p "$d"; mv "$f" "$d/file$i.bin"; i=$((i + 1))
    done
    rmdir "$out/.tmp-split" ;;
  s3) # permission/ownership change on a modest tree (50 files, 4 KiB each)
    mkdir -p "$out/files"
    stream $((50 * 4096)) | split -b 4096 -d -a 2 - "$out/files/f"
    chmod 0644 "$out"/files/f* ;;
  s4) # metadata only: no context files
    : ;;
  *) echo "unknown scenario $scn" >&2; exit 2 ;;
esac
cp "$HERE/$scn/Dockerfile" "$out/Dockerfile"
# normalise mtimes so tar/layer content does not depend on generation time
find "$out" -exec touch -h -d '2026-01-01T00:00:00Z' {} +
