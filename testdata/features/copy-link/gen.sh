#!/usr/bin/env bash
# Builds ctx/n.tar: u/n.txt without an entry for the directory u/. No binary is kept in git. Usage: CTX=dir bash gen.sh
set -euo pipefail
: "${CTX:?CTX not set}"
python3 - "$CTX/n.tar" <<'PY'
import io, sys, tarfile
with tarfile.open(sys.argv[1], "w", format=tarfile.USTAR_FORMAT) as tf:
    ti = tarfile.TarInfo("u/n.txt"); ti.mode = 0o644; ti.mtime = 1735689600; ti.size = 2
    tf.addfile(ti, io.BytesIO(b"n\n"))
PY
