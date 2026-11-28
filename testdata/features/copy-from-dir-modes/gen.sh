#!/bin/sh
# Git stores only 644/755: set the odd modes here. Usage: CTX=dir sh gen.sh (after copying ctx/ to $CTX).
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 700 "$CTX/tree" "$CTX/tree/sub"
chmod 600 "$CTX/tree/a.txt"
