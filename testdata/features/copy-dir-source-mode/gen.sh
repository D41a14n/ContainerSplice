#!/bin/sh
# Git stores only 644/755: set the odd directory modes here. Usage: CTX=dir sh gen.sh (after copying ctx/ to $CTX).
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 700 "$CTX/d"
chmod 750 "$CTX/d/sub"
