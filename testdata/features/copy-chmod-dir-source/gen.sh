#!/bin/sh
# Git stores no directory modes: set the source directory modes here. Usage: CTX=dir sh gen.sh (after ctx/ was copied to $CTX).
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 0700 "$CTX/dirsrc"
chmod 0750 "$CTX/dirsrc/sub"
chmod 0755 "$CTX/dirsrc/sub/exec.sh"
