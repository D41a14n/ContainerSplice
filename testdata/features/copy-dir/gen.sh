#!/usr/bin/env bash
# Adds what git cannot hold portably: relative symlinks and an empty directory. $CTX = work copy of ctx/.
set -euo pipefail
ln -s a.txt "$CTX/app/link-to-a"
ln -s sub/b.txt "$CTX/app/link-to-b"
mkdir -p "$CTX/app/empty"
