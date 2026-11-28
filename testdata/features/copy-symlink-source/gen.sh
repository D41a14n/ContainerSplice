#!/usr/bin/env bash
# a symlink SOURCE inside the context (git cannot hold it portably). $CTX = work copy of ctx/.
set -euo pipefail
ln -s real.txt "$CTX/link.txt"
