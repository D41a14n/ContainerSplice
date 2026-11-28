#!/usr/bin/env bash
# a symlink to a DIRECTORY inside the context (git cannot hold it portably). $CTX = work copy of ctx/.
set -euo pipefail
: "${CTX:?CTX not set}"
ln -s real "$CTX/dirlink"
