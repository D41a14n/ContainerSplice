#!/usr/bin/env bash
# Builds ctx/arc.tar with entries git cannot hold: setuid/setgid files, a sticky directory and archive-owned entries. Usage: CTX=dir bash gen.sh
set -euo pipefail
: "${CTX:?CTX not set}"
python3 - "$CTX/arc.tar" <<'PY'
import io, sys, tarfile
tf = tarfile.open(sys.argv[1], "w", format=tarfile.USTAR_FORMAT)
def add(name, kind, mode, uid, gid, data=b""):
    ti = tarfile.TarInfo(name); ti.mode = mode; ti.uid = uid; ti.gid = gid; ti.mtime = 1735689600
    if kind == "dir":
        ti.type = tarfile.DIRTYPE; tf.addfile(ti)
    else:
        ti.size = len(data); tf.addfile(ti, io.BytesIO(data))
add("owned", "file", 0o644, 1234, 1234, b"owned by 1234\n")
add("plain", "file", 0o644, 0, 0, b"plain\n")
add("suid", "file", 0o4755, 0, 0, b"suid\n")
add("sgid", "file", 0o2755, 0, 0, b"sgid\n")
add("sticky", "dir", 0o1777, 0, 0)
add("sticky/inner", "file", 0o644, 0, 0, b"inner\n")
tf.close()
PY
