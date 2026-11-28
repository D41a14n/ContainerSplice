#!/usr/bin/env python3
"""Aggregate one gate run into GATE.md (docs/FEATURE-GATE.md section 3.3/3.4). Python 3, stdlib only.

usage: report.py DIR [FEATURES_ROOT] [--speed SUBDIR] [--out FILE]
                                            write DIR/GATE.md (default); --speed speed-cross --out GATE-cross.md reports the cross-registry scenario
       report.py --rerun-list DIR           print features whose preliminary verdict is SLOWER with overlapping ranges
                                            and no rerun yet (run-gate.sh re-runs those once with n=10)

DIR contains: environment.txt, conformance/<feature>.json, speed/<feature>.tsv
speed TSV columns: pass(main|rerun) iter position tool seconds exit [lo_tx xin xout yin yout reqx reqy]
  tool in ctrsp|ctrsp-inspect|docker-cold|docker-nocache|crane (crane is a CONTROL: shown, never part of the verdict)
  lo_tx = loopback bytes transmitted (loopback counts every byte once and cannot tell direction); xin/xout and yin/yout = bytes the base registry X and the
  target registry Y (cross-registry scenario) RECEIVED from clients (uploads) and SENT to clients (downloads), read from the registry containers' eth0 counters;
  reqx/reqy = registry request counts of the run as key=value pairs (bench/features/regcount.py). Older 6- and 7-column files stay readable.
`ctrsp` is the shipped default; `ctrsp-inspect` is `ctrsp build --inspect-base` (Docker-exact directory entries, downloads the base layers it needs).
Since D-048 the default inspects registry bases too, so both series are the same build (before D-048 the default did not inspect, D-025).
The verdict is computed for `ctrsp` (the default); the `ctrsp-inspect` verdict is reported next to it. A `ctrsp-noinspect` series
(`GATE_NOINSPECT=1`, `--no-inspect-base`) may be present in the TSV as a control; it is ignored here.
Verdict rules: docs/FEATURE-GATE.md section 3.4 as fixed by D-019 (D-018 is superseded):
  FASTER      ctrsp's slowest iteration is below the fastest iteration of BOTH Docker baselines
  PARITY      ctrsp median below both Docker medians, but the ranges overlap
  NOISE-ZONE  ctrsp median above either Docker median by <= 10%: automatic re-run at n=10
  SLOWER      ctrsp median above either Docker median by > 10%, or still above either median after the re-run: second review required
Every PARITY, NOISE-ZONE and SLOWER row is re-run once at n=10 (pass=rerun); the verdict comes from the re-run (a NOISE-ZONE rerun result
is SLOWER), the main-pass verdict is shown next to it. Failed timed runs (exit != 0) are excluded from the statistics and counted per row.
"""
import fnmatch
import glob
import json
import os
import re
import statistics
import sys

TOOLS = ["ctrsp", "docker-cold", "docker-nocache"]
INSPECT = "ctrsp-inspect"  # optional: absent in results older than D-025
CRANE = "crane"  # optional control tool, never part of a verdict
SPEED = "speed"  # sub directory with the speed TSVs (speed-cross for the cross-registry scenario)


def _int(p, i):
    try:
        return int(p[i])
    except (IndexError, ValueError):
        return None


def parse_reqs(s):
    """'blob_get=1,blob_head=2,...' -> dict of ints ('-' or empty -> None)."""
    if not s or s == "-":
        return None
    out = {}
    for kv in s.split(","):
        k, _, v = kv.partition("=")
        try:
            out[k] = int(v)
        except ValueError:
            pass
    return out


def load_speed(path):
    rows = {"main": [], "rerun": []}
    if not os.path.isfile(path):
        return rows
    with open(path, encoding="utf-8") as f:
        for line in f:
            p = line.rstrip("\n").split("\t")
            if len(p) < 6 or p[0] not in rows:
                continue
            rows[p[0]].append({"iter": int(p[1]), "pos": int(p[2]), "tool": p[3], "sec": float(p[4]), "exit": int(p[5]), "bytes": int(p[6]) if len(p) > 6 else None,
                                  "xin": _int(p, 7), "xout": _int(p, 8), "yin": _int(p, 9), "yout": _int(p, 10),
                                  "reqx": parse_reqs(p[11]) if len(p) > 11 else None, "reqy": parse_reqs(p[12]) if len(p) > 12 else None})
    return rows


def stats(rows, tool):
    ok = [r["sec"] for r in rows if r["tool"] == tool and r["exit"] == 0]
    bad = [r for r in rows if r["tool"] == tool and r["exit"] != 0]
    if not ok:
        return None, len(bad)
    by = [r["bytes"] for r in rows if r["tool"] == tool and r["exit"] == 0 and r.get("bytes") is not None]
    okrows = [r for r in rows if r["tool"] == tool and r["exit"] == 0]
    def med_mb(f):
        v = [f(r) for r in okrows if f(r) is not None]
        return (statistics.median(v) / 1e6) if v else None
    def req_med(key):
        v = []
        for r in okrows:
            if r.get("reqx") is None:
                continue
            v.append(sum((r.get(side) or {}).get(key, 0) for side in ("reqx", "reqy")))
        return statistics.median(v) if v else None
    return {"n": len(ok), "median": statistics.median(ok), "min": min(ok), "max": max(ok),
            "mb": (statistics.median(by) / 1e6) if by else None,
            "up_mb": med_mb(lambda r: None if r.get("xin") is None else (r["xin"] + (r.get("yin") or 0))),
            "down_mb": med_mb(lambda r: None if r.get("xout") is None else (r["xout"] + (r.get("yout") or 0))),
            "blob_up": req_med("blob_up"), "blob_get": req_med("blob_get"), "blob_head": req_med("blob_head")}, len(bad)


def verdict(st, after_rerun=False, tool="ctrsp"):
    """Returns (verdict, worst excess of the tool's median over a Docker median or None)."""
    if any(st.get(t) is None for t in TOOLS) or st.get(tool) is None:
        return "INVALID", None
    cf = st[tool]
    dockers = [st["docker-cold"], st["docker-nocache"]]
    excess = max(cf["median"] / d["median"] - 1 for d in dockers)
    if excess > 0.10:
        return "SLOWER", excess
    if excess > 0:
        return ("SLOWER" if after_rerun else "NOISE-ZONE"), excess
    if cf["max"] < min(d["min"] for d in dockers):
        return "FASTER", excess
    return "PARITY", excess


def feature_stats(speed):
    use = speed["rerun"] if speed["rerun"] else speed["main"]
    st, bad = {}, {}
    for t in TOOLS + [INSPECT, CRANE]:
        st[t], bad[t] = stats(use, t)
    return st, bad, bool(speed["rerun"])


def size_class(froot, feat):
    p = os.path.join(froot, feat, "FEATURE.md")
    if os.path.isfile(p):
        with open(p, encoding="utf-8") as f:
            for line in f:
                if line.lower().startswith("size class:"):
                    return line.split(":", 1)[1].strip().split()[0]
    return "small"


def features_in(d):
    names = set()
    for sub in ("conformance", "speed"):
        for p in glob.glob(os.path.join(d, SPEED if sub == "speed" else sub, "*.json" if sub == "conformance" else "*.tsv")):
            names.add(os.path.splitext(os.path.basename(p))[0])
    return sorted(names)


TOOLS_ALL = ["ctrsp", INSPECT, "docker-cold", "docker-nocache"]


def mbs(st):
    """Median registry MB uploaded/downloaded per run for ctrsp | ctrsp --inspect-base | docker-cold | docker-nocache; falls back to the loopback
    transmitted MB (no direction) for results without the registry counters."""
    out = []
    for t in TOOLS_ALL:
        x = st.get(t)
        if not x:
            out.append("n/a")
        elif x.get("up_mb") is not None:
            out.append("%.1f up/%.1f down" % (x["up_mb"], x["down_mb"] or 0.0))
        elif x.get("mb") is not None:
            out.append("%.1f lo" % x["mb"])
        else:
            out.append("n/a")
    return " | ".join(out)


def reqs_cell(st):
    """Median blob requests per run: upload operations (POST+PATCH+PUT) / GETs / HEADs, per tool."""
    out = []
    for t in TOOLS_ALL + [CRANE]:
        x = st.get(t)
        out.append("n/a" if not x or x.get("blob_up") is None else "%g/%g/%g" % (x["blob_up"], x["blob_get"], x["blob_head"]))
    return " | ".join(out)


def fmt(st):
    if not st:
        return "n/a"
    return "%.3f (%.3f-%.3f) n=%d" % (st["median"], st["min"], st["max"], st["n"])


def apply_kd(c, froot, feat):
    """Raw conformance JSON is never edited. Results written before the KD-id rule carry a KNOWN reason without an id: map it to the
    deviation id from the feature's current FEATURE.md KNOWN lines (same pattern) at report time."""
    import re
    pats = []
    p = os.path.join(froot, feat, "FEATURE.md")
    if os.path.isfile(p):
        with open(p, encoding="utf-8") as f:
            for line in f:
                if line.startswith("KNOWN:"):
                    pat, _, why = line[6:].strip().partition(" -- ")
                    m = re.search(r"KD-\d+", why)
                    if m:
                        pats.append((pat.strip(), why.strip()))
    for d in c.get("diffs", []):
        if d.get("known") and not d["known"].startswith("KD-"):
            for pat, why in pats:
                if fnmatch.fnmatchcase(d["key"], pat):
                    d["known"] = why + " (id mapped from FEATURE.md at report time; raw result recorded: " + d["known"] + ")"
                    break
    return c


def conf_cell(c):
    if c is None:
        return "not run"
    if c["status"] == "PASS":
        ids = sorted({d["known"].split()[0] for d in c["diffs"] if d.get("known")})
        return "PASS" if not ids else "PASS (known: %s)" % ", ".join(ids)
    if c["status"] == "FAIL":
        return "FAIL (%d)" % sum(1 for d in c["diffs"] if not d.get("known"))
    if c["status"] == "REFUSED":
        return "REFUSED as declared"
    return "ERROR"


def main(argv):
    global SPEED
    out_name = "GATE.md"
    argv = list(argv)
    for opt in ("--speed", "--out"):
        if opt in argv:
            i = argv.index(opt)
            val = argv[i + 1]
            del argv[i:i + 2]
            if opt == "--speed":
                SPEED = val
            else:
                out_name = val
    if len(argv) >= 3 and argv[1] == "--rerun-list":
        d = argv[2]
        for feat in features_in(d):
            sp = load_speed(os.path.join(d, SPEED, feat + ".tsv"))
            if sp["rerun"] or not sp["main"]:   # already re-run, or no timing at all (refusal fixtures have no main pass)
                continue
            st, _, _ = feature_stats({"main": sp["main"], "rerun": []})
            v, _ = verdict(st)
            vi = verdict(st, tool=INSPECT)[0] if st.get(INSPECT) else "FASTER"
            if v in ("PARITY", "NOISE-ZONE", "SLOWER", "INVALID") or vi in ("PARITY", "NOISE-ZONE", "SLOWER"):
                print(feat)
        return 0
    if len(argv) < 2:
        print(__doc__)
        return 2
    d = argv[1]
    froot = argv[2] if len(argv) > 2 else os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "testdata", "features")
    env = {}
    ep = os.path.join(d, "environment.txt")
    if os.path.isfile(ep):
        with open(ep, encoding="utf-8") as f:
            for line in f:
                k, _, v = line.rstrip("\n").partition("=")
                env[k] = v
    feats = features_in(d)
    has_inspect = any(INSPECT in open(q, encoding="utf-8").read() for q in glob.glob(os.path.join(d, SPEED, "*.tsv")))
    ntools = "four" if has_inspect else "three"
    lines = ["# Feature gate results", "",
             "Run: %s on %s (%s), ctrsp %s (binary sha256 %s)." % (env.get("timestamp_utc", "?"), env.get("instance_type", "?"),
                                                              env.get("kernel", "?"), env.get("ctrsp_git_sha", "?"), env.get("ctrsp_sha256", "?")[:16]),
             "Scenario: %s. Docker %s, buildx %s; registry:2 on localhost:5000 (+ localhost:5001 as target in the cross-registry scenario); seconds, wall clock of build plus push; order of the %s tools randomised per iteration; "
             "one discarded warm-up pass per feature; page cache dropped before every run. Details: environment.txt, raw data in speed/*.tsv and conformance/*.json." % (
                 "cross-registry (base in registry X, target in registry Y)" if SPEED == "speed-cross" else "same registry for base and target",
                 env.get("docker", "?"), env.get("buildx", "?"), ntools), "",
             "| feature | size | conformance%s | ctrsp median s (min-max, n) | ctrsp --inspect-base | docker-cold | docker-nocache | ctrsp vs worst docker median | registry MB up/down per run (ctrsp / inspect / cold / nocache) | failed timed runs | verdict (default ctrsp) | verdict (--inspect-base) |" % (" (ctrsp --inspect-base)" if has_inspect else ""),
             "|---|---|---|---|---|---|---|---|---|---|---|---|"]
    notes, slower = [], []
    for feat in feats:
        cp = os.path.join(d, "conformance", feat + ".json")
        c = None
        if os.path.isfile(cp):
            with open(cp, encoding="utf-8") as f:
                c = apply_kd(json.load(f), froot, feat)
        sp = load_speed(os.path.join(d, SPEED, feat + ".tsv"))
        st, bad, rerun = feature_stats(sp)
        v, pct = verdict(st, after_rerun=rerun)
        if c and c["status"] == "REFUSED" and st["ctrsp"] is None:
            v, pct = "n/a (refusal fixture, no timing)", None
        extra = ""
        if rerun:
            mst, _, _ = feature_stats({"main": sp["main"], "rerun": []})
            extra = " (rerun n=10; main pass: %s)" % verdict(mst)[0]
        if v == "SLOWER":
            slower.append(feat)
        nfail = sum(bad.values())
        ntot = sum((st[t] or {"n": 0})["n"] for t in TOOLS + [INSPECT]) + nfail
        failed = "%d of %d" % (nfail, ntot) + ("" if not nfail else " (" + ", ".join("%s=%d" % (t, n) for t, n in bad.items() if n) + ")")
        vi = verdict(st, after_rerun=rerun, tool=INSPECT)[0] if st.get(INSPECT) else "n/a"
        lines.append("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s%s | %s |" % (
            feat, size_class(froot, feat), conf_cell(c), fmt(st["ctrsp"]), fmt(st[INSPECT]) if st.get(INSPECT) else "n/a",
            fmt(st["docker-cold"]), fmt(st["docker-nocache"]),
            "n/a" if pct is None else "%+.0f%%" % (pct * 100), mbs(st).replace(" | ", " / "), failed, v, extra, vi))
        if c and c["status"] != "PASS" or (c and any(x.get("known") for x in c["diffs"])):
            notes.append((feat, c))
    lines += ["", "### Registry requests per run (median of blob upload operations POST+PATCH+PUT / blob GETs / blob HEADs; ctrsp | ctrsp --inspect-base | docker-cold | docker-nocache | crane control)", "",
              "| feature | requests |", "|---|---|"]
    ctrl = []
    for feat in feats:
        spq = load_speed(os.path.join(d, SPEED, feat + ".tsv"))
        stq, _, _ = feature_stats(spq)
        lines.append("| %s | %s |" % (feat, reqs_cell(stq)))
        if stq.get(CRANE):
            ctrl.append("%s: crane (control, not in the verdict) median %.3f s (%.3f-%.3f) vs ctrsp %.3f s" % (
                feat, stq[CRANE]["median"], stq[CRANE]["min"], stq[CRANE]["max"], stq["ctrsp"]["median"] if stq.get("ctrsp") else float("nan")))
    if ctrl:
        lines += ["", "Control tool (`crane append` of a layer built with tar; only fixtures with a `crane.txt`): " + "; ".join(ctrl)]
    if has_inspect:
        lines += ["", "Conformance is checked on images built with `ctrsp build --inspect-base` (D-025); the default mode does not create directory entries over a registry base (accepted deviation KD-002, an informational note is printed). Speed: `ctrsp` is the shipped default and decides the verdict; `ctrsp --inspect-base` downloads the base layers it needs and is expected to be slower on cold bases."]
    lines += ["", "Conformance PASS means: no difference outside the `KNOWN:` lines of the feature's FEATURE.md. 'PASS (known: KD-nnn)' is NOT 'conformant': each id is a deviation from Docker in the known-deviations register (D-019). Layer counts and image history are not part of conformance.", ""]
    dflt = sorted(glob.glob(os.path.join(d, "conformance-default", "*.json")))
    if dflt:
        lines += ["## default mode conformance", "",
                  "ctrsp built WITHOUT `--inspect-base` against Docker: the shipped default, which since D-048 inspects registry bases and must be Docker-identical. No fixture carries `KNOWN-DEFAULT:` lines any more; any difference is a FAIL. (Results older than D-048 were built with a default that did not inspect registry bases, D-025, and used `KNOWN-DEFAULT:` lines with deviation id `KD-002-default`.)", "",
                  "| feature | result | differences |", "|---|---|---|"]
        for q in dflt:
            feat = os.path.splitext(os.path.basename(q))[0]
            with open(q, encoding="utf-8") as f:
                c = json.load(f)
            diffs = ", ".join("`%s`%s" % (x["key"], " (known)" if x.get("known") else " **UNLISTED**") for x in c.get("diffs", [])) or "none"
            lines.append("| %s | %s | %s |" % (feat, conf_cell(c), diffs if not c.get("error") else "error: " + c["error"]))
        lines.append("")
    if slower:
        lines += ["## SLOWER verdicts (second review required, FEATURE-GATE.md 3.3)", ""] + ["- " + s for s in slower] + [""]
    if notes:
        lines += ["## Conformance details", ""]
        for feat, c in notes:
            lines.append("### %s: %s" % (feat, c["status"]))
            if c.get("error"):
                lines.append("error: `%s`" % c["error"])
            lines.append("layers: %s" % json.dumps(c.get("info", {}), sort_keys=True))
            lines.append("")
            for x in c["diffs"]:
                lines.append("- `%s` docker=`%s` ctrsp=`%s` -> %s" % (
                    x["key"], json.dumps(x["docker"], sort_keys=True), json.dumps(x["ctrsp"], sort_keys=True),
                    ("known: " + x["known"]) if x.get("known") else "**UNLISTED (FAIL)**"))
            lines.append("")
    with open(os.path.join(d, out_name), "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
