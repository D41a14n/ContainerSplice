#!/bin/sh
# Git stores only 644/755, so the odd source modes are set here. Usage: CTX=dir sh gen.sh (run after copying ctx/ to $CTX).
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 600 "$CTX/secret.txt"
chmod 400 "$CTX/readonly.txt"
chmod 755 "$CTX/run.sh"
chmod 700 "$CTX/private"
chmod 640 "$CTX/private/key"
