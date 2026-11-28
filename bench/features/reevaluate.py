#!/usr/bin/env python3
"""Offline reclassification of STORED conformance results (stdlib only). Raw files are never modified.

usage: reevaluate.py RAW_CONFORMANCE_DIR BASE_DIRS_FILE OUT_DIR

Stored results hold only the differences, not the layer trees, so the merged-view comparator (conformance.py) cannot be re-run on them.
This helper approximates it: a stored `fs.only-docker:<path>` diff is reclassified as `KD-010-cosmetic` when
  - the Docker entry is a directory with mode 0755 and uid/gid 0 (what a base directory looks like), and
  - <path> is listed in BASE_DIRS_FILE (one absolute directory path per line: the directories that already exist in the base image).
Everything else keeps its original classification. The output JSON files carry `"reclassified_offline": true` and the reason on each
changed diff. The status is recomputed but NEVER plain PASS: a row with nothing left unlisted that depended on a reclassification is
`PASS-CANDIDATE`, a row that was PASS before stays `PASS`, and FAIL stays FAIL.
Limits: (1) the base-dirs list is a file the user must pass and is UNVERIFIED input: this script cannot check that the base really contains those
directories. (2) It checks that DOCKER's entry is root:root 0755, not what the BASE's entry is; if the base directory had another mode, the
reclassification would hide a real difference. (3) It is assumption-based and superseded by a real merged-view run (conformance.py on the
raw images, gate run 4).
"""
import glob
import json
import os
import sys


def main(argv):
    if len(argv) != 4:
        print(__doc__)
        return 2
    raw, basefile, out = argv[1:]
    with open(basefile, encoding="utf-8") as f:
        base = {l.strip() for l in f if l.strip() and not l.startswith("#")}
    os.makedirs(out, exist_ok=True)
    rows = []
    for p in sorted(glob.glob(os.path.join(raw, "*.json"))):
        with open(p, encoding="utf-8") as f:
            r = json.load(f)
        feat = os.path.splitext(os.path.basename(p))[0]
        before = r["status"]
        changed = 0
        for d in r.get("diffs", []):
            k = d["key"]
            v = d.get("docker") or {}
            if (not d.get("known") and k.startswith("fs.only-docker:") and k[len("fs.only-docker:"):] in base
                    and v.get("type") == "dir" and v.get("mode") == 0o755 and v.get("uid") == 0 and v.get("gid") == 0):
                d["known"] = "KD-010-cosmetic (reclassified offline: base directory re-emitted by Docker with identical mode/owner)"
                changed += 1
        if r["status"] in ("PASS", "FAIL"):
            if any(not d.get("known") for d in r.get("diffs", [])):
                r["status"] = "FAIL"
            elif changed:
                r["status"] = "PASS-CANDIDATE"
        r["reclassified_offline"] = True
        with open(os.path.join(out, feat + ".json"), "w", encoding="utf-8") as f:
            json.dump(r, f, indent=1, sort_keys=True)
        rows.append((feat, before, r["status"], changed, [d["key"] for d in r.get("diffs", []) if not d.get("known")]))
    lines = ["| feature | raw status | reclassified status | diffs reclassified | remaining unlisted |", "|---|---|---|---|---|"]
    for feat, b, a, c, rest in rows:
        lines.append("| %s | %s | %s | %d | %s |" % (feat, b, a, c, ", ".join("`%s`" % x for x in rest) or "-"))
    with open(os.path.join(out, "RECLASSIFIED.md"), "w", encoding="utf-8") as f:
        f.write("Reclassified offline, assumption-based (the base-dirs list is an unverified expectation), superseded by gate run 4.\n\n# Offline reclassification (NOT a new measurement)\n\nSee bench/features/reevaluate.py. Raw results are unchanged; PASS-CANDIDATE = would pass if the base-dirs list is right.\n\n" + "\n".join(lines) + "\n")
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
