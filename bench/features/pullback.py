#!/usr/bin/env python3
"""Compare the image ctrsp PUSHED (pulled back as an OCI layout, e.g. `crane pull --format oci`) with the one it wrote with --layout.
usage: pullback.py PUSHED_LAYOUT LAYOUT_DIR           (stdlib only; prints one line of key=value pairs)

diffids   per-layer uncompressed digests (rootfs.diff_ids) equal, in order
config    image config content equal (JSON equality; media types are not part of the config)
manifest  the two image manifests are byte-identical (same media types, same layer digests): the strict check
The harness requires strict equality for non-scratch fixtures; for `FROM scratch` fixtures it accepts diffids+config equality and prints
the manifest difference as informational (push may use Docker media types where the layout is forced to OCI).
"""
import json
import os
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import conformance as C  # noqa: E402


def manifest_digest(root):
    with open(os.path.join(root, "index.json"), encoding="utf-8") as f:
        return json.load(f)["manifests"][0]["digest"]


def main(argv):
    if len(argv) != 3:
        print(__doc__)
        return 2
    with tempfile.TemporaryDirectory() as scratch:
        a = C.load_image(argv[1], scratch)
        b = C.load_image(argv[2], scratch)
        out = {
            "diffids": "eq" if a["diff_ids"] == b["diff_ids"] else "diff",
            "config": "eq" if a["config"] == b["config"] else "diff",
            "manifest": "eq" if manifest_digest(a["root"]) == manifest_digest(b["root"]) else "diff",
        }
    print(" ".join("%s=%s" % kv for kv in out.items()))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
