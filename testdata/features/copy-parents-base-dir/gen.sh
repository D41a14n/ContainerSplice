#!/bin/sh
# Git stores only 644/755: the context's etc is 0700, so COPY --parents replaces the base /etc (0755) with a 0700 /etc, as Docker does.
set -eu
: "${CTX:?set CTX to the build context directory}"
chmod 700 "$CTX/etc"
