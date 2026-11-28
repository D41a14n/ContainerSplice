#!/usr/bin/env bash
# Generates 5000 files x 10 KiB (incompressible, deterministic AES-CTR stream) in 50 directories under $CTX/app. Same bytes as bench scenario s2.
set -euo pipefail
: "${CTX:?CTX not set}"
mkdir -p "$CTX/app" "$CTX/.tmp-split"
head -c $((5000 * 10240)) /dev/zero | openssl enc -aes-128-ctr -K 00112233445566778899aabbccddeeff -iv 000102030405060708090a0b0c0d0e0f \
  | split -b 10240 -d -a 4 - "$CTX/.tmp-split/f"
i=0
for f in "$CTX"/.tmp-split/f*; do
  d="$CTX/app/dir$(printf '%02d' $((i % 50)))"
  mkdir -p "$d"; mv "$f" "$d/file$i.bin"; i=$((i + 1))
done
rmdir "$CTX/.tmp-split"
find "$CTX/app" -type f -exec chmod 0644 {} +
