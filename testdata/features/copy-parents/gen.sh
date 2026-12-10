#!/bin/sh
# Git stores only 644/755: set the context directory modes that COPY --parents copies. Usage: CTX=dir sh gen.sh.
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 750 "$CTX/a"
chmod 700 "$CTX/a/b"
chmod 700 "$CTX/p/s"
chmod 750 "$CTX/q/s"
