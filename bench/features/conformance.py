#!/usr/bin/env python3
"""Conformance comparator for the feature gate (docs/FEATURE-GATE.md section 3.1). Python 3, stdlib only.

usage: conformance.py DOCKER_OCI CTRSP_OCI [--known FEATURE.md] [--json OUT.json] [--base-layers N] [--mode inspect|default]
                      [--platform os/arch[/variant]]

DOCKER_OCI / CTRSP_OCI are either an OCI layout directory (ctrsp build --layout) or a tar of one
(docker buildx build --output type=oci,dest=x.tar). Image indexes are resolved to linux/amd64, or to --platform (variant compared only when given).

Normalised away: created, media types, layer compression, tar mtimes, attestation manifests, the history's times and comments,
and BuildKit's " # buildkit" suffix on COPY/ADD history text.
Compared (merged view: all layers of each image are flattened, so base content cancels out and only real differences remain):
  config   Env, User, WorkingDir, Entrypoint, Cmd, Labels, ExposedPorts, Volumes, StopSignal, Healthcheck, Shell, OnBuild
           (plus architecture, os and the top-level author that MAINTAINER sets, key config.author).
           Empty values (null, [], {}, "") are equal.
  layers   every layer of each image is flattened (later layer wins, whiteouts applied) and the merged trees are compared per path:
           type, mode (permission bits incl. setuid/setgid/sticky), uid, gid, size, sha256 of content, symlink target.
           A base directory re-emitted by Docker with the same mode/owner is therefore not a difference; with a different mode/owner it is.
  history  one entry per instruction in both images, same count, same created_by text and same empty_layer flag (D-141).
  layers.count  the number of layers must be equal, apart from KD-018 below.
Known limit: hardlinks are compared by link name (type and target path), not by the target's content or inode sharing.
Built-in known difference, applied to every feature (user decision 2026-12-29, not a FEATURE.md line):
  KD-018  WORKDIR on a directory that already exists: Docker writes an empty layer (no file in it), ctrsp writes none and marks
          the history entry empty_layer. Accepted only when the entries are otherwise equal (same "WORKDIR <path>" text) and the
          layer counts differ by exactly the number of such entries.
  KD-019  ctrsp writes a history entry for ONBUILD ("ONBUILD <trigger>", empty_layer); Docker writes none. Such ctrsp-only
          entries are set aside before the history is compared; an "ONBUILD " entry with a layer, or one in Docker's
          history, is not covered.

Difference keys (what FEATURE.md `KNOWN:` lines match with fnmatch):
  config.<Field>                       e.g. config.Env
  fs.only-docker:<path>                path present only in the Docker image
  fs.only-ctrsp:<path>                 path present only in the ctrsp image
  fs.diff:<path>:<attr>                attr in type|mode|uid|gid|size|sha256|link
  history.count                        different number of history entries
  history.<n>:created_by|empty_layer   entry n (0-based, whole history) differs
  layers.count                         different number of layers (beyond KD-018)

FEATURE.md line format:  KNOWN: <fnmatch pattern> -- KD-nnn <reason>
Default-mode lines:      KNOWN-DEFAULT: <fnmatch pattern> -- KD-nnn-default <reason>
  KNOWN-DEFAULT lines apply ONLY with --mode default (ctrsp built WITHOUT --inspect-base); with the default --mode inspect they are ignored.
  Since D-048 the shipped default inspects registry bases and must match Docker, so fixtures no longer carry KNOWN-DEFAULT lines; the
  mechanism stays for reading results older than D-048.
The reason MUST carry a deviation id from the known-deviations register (D-019); a KNOWN line without one is ignored (the difference then FAILs).
Exit codes: 0 PASS (no differences, or only known ones), 1 FAIL (unlisted difference), 2 ERROR (could not read an image).
"""
import fnmatch
import hashlib
import json
import os
import re
import sys
import tarfile
import tempfile

CONFIG_FIELDS = ["Env", "User", "WorkingDir", "Entrypoint", "Cmd", "Labels", "ExposedPorts", "Volumes",
                 "StopSignal", "Healthcheck", "Shell", "OnBuild"]
INDEX_TYPES = ("application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json")


class ImageError(Exception):
    pass


def open_layout(path, scratch):
    """Return the directory of an OCI layout; extract it first when `path` is a tar."""
    if os.path.isdir(path):
        return path
    if not os.path.isfile(path):
        raise ImageError("no such file or directory: %s" % path)
    dest = tempfile.mkdtemp(prefix="oci-", dir=scratch)
    with tarfile.open(path, "r:*") as tf:
        for m in tf:
            name = os.path.normpath(m.name)
            if name.startswith("..") or os.path.isabs(name):
                raise ImageError("unsafe path in tar: %s" % m.name)
            target = os.path.join(dest, name)
            if m.isdir():
                os.makedirs(target, exist_ok=True)
            elif m.isreg():
                os.makedirs(os.path.dirname(target), exist_ok=True)
                with tf.extractfile(m) as src, open(target, "wb") as out:
                    while True:
                        buf = src.read(1 << 20)
                        if not buf:
                            break
                        out.write(buf)
    return dest


def blob_path(root, digest):
    algo, _, hexd = digest.partition(":")
    return os.path.join(root, "blobs", algo, hexd)


def read_json(root, digest):
    try:
        with open(blob_path(root, digest), "rb") as f:
            return json.load(f)
    except OSError as e:
        raise ImageError("blob %s: %s" % (digest, e))


# Platform an index is resolved to: (os, architecture, variant or None). Set by --platform.
WANT = ("linux", "amd64", None)


def pick_manifest(root, desc, depth=0):
    """Follow indexes down to one image manifest for WANT (default linux/amd64), skipping attestation manifests."""
    if depth > 4:
        raise ImageError("index nesting too deep")
    doc = read_json(root, desc["digest"])
    if doc.get("mediaType") in INDEX_TYPES or "manifests" in doc:
        cands = []
        for m in (doc.get("manifests") or []):
            if (m.get("annotations") or {}).get("vnd.docker.reference.type") == "attestation-manifest":
                continue
            p = m.get("platform") or {}
            if p and (p.get("os") != WANT[0] or p.get("architecture") != WANT[1]
                      or (WANT[2] is not None and p.get("variant") != WANT[2])):
                continue
            if p.get("os") == "unknown":
                continue
            cands.append(m)
        if not cands:
            raise ImageError("index has no %s image manifest" % "/".join(x for x in WANT if x))
        return pick_manifest(root, cands[0], depth + 1)
    return doc


def load_image(path, scratch):
    root = open_layout(path, scratch)
    try:
        with open(os.path.join(root, "index.json"), "rb") as f:
            index = json.load(f)
    except OSError as e:
        raise ImageError("%s: no index.json (%s)" % (path, e))
    ms = index.get("manifests") or []
    if not ms:
        raise ImageError("%s: empty index.json" % path)
    manifest = pick_manifest(root, ms[0])
    cfg = read_json(root, manifest["config"]["digest"])
    layers = [(l["digest"], l.get("size", 0)) for l in (manifest.get("layers") or [])]  # Docker writes "layers": null for an image without layers
    return {"root": root, "config": cfg, "layers": layers, "diff_ids": (cfg.get("rootfs") or {}).get("diff_ids") or []}


def norm_empty(v):
    if v in (None, "", [], {}):
        return None
    return v


def config_view(cfg):
    c = cfg.get("config") or {}
    out = {f: norm_empty(c.get(f)) for f in CONFIG_FIELDS}
    out["architecture"] = cfg.get("architecture")
    out["os"] = cfg.get("os")
    out["author"] = norm_empty(cfg.get("author"))
    return out


def norm_path(name):
    n = name
    while n.startswith("./"):
        n = n[2:]
    n = n.strip("/")
    return "/" + n if n and n != "." else "/"


def read_layer(root, digest):
    """Yield (path, attrs) for every tar entry of a layer blob (gzip or plain tar)."""
    p = blob_path(root, digest)
    with open(p, "rb") as f:
        magic = f.read(4)
    if magic[:4] == b"\x28\xb5\x2f\xfd":
        raise ImageError("zstd-compressed layer %s: not supported by this comparator (stdlib only)" % digest)
    entries = []
    with tarfile.open(p, "r:*") as tf:
        for m in tf:
            path = norm_path(m.name)
            if m.isdir():
                typ = "dir"
            elif m.isreg():
                typ = "file"
            elif m.issym():
                typ = "symlink"
            elif m.islnk():
                typ = "hardlink"
            else:
                typ = "other:%s" % m.type.decode("latin1")
            a = {"type": typ, "mode": m.mode & 0o7777, "uid": m.uid, "gid": m.gid}
            if typ == "file":
                h = hashlib.sha256()
                src = tf.extractfile(m)
                while True:
                    buf = src.read(1 << 20)
                    if not buf:
                        break
                    h.update(buf)
                a["size"] = m.size
                a["sha256"] = h.hexdigest()
            if typ in ("symlink", "hardlink"):
                a["link"] = m.linkname if typ == "symlink" else norm_path(m.linkname)
            entries.append((path, a))
    return entries


def flatten(root, layers):
    fsmap = {}
    for digest, _size in layers:
        for path, a in read_layer(root, digest):
            base = os.path.basename(path)
            parent = os.path.dirname(path)
            if base == ".wh..wh..opq":
                prefix = parent.rstrip("/") + "/"
                for k in [k for k in fsmap if k.startswith(prefix)]:
                    del fsmap[k]
                continue
            if base.startswith(".wh."):
                victim = (parent.rstrip("/") + "/" + base[4:])
                for k in [k for k in fsmap if k == victim or k.startswith(victim + "/")]:
                    del fsmap[k]
                continue
            fsmap[path] = a
    return fsmap


def parse_known(path, mode="inspect"):
    pats = []
    if not path or not os.path.isfile(path):
        return pats
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            tag = "KNOWN:" if line.startswith("KNOWN:") else ("KNOWN-DEFAULT:" if mode == "default" and line.startswith("KNOWN-DEFAULT:") else None)
            if tag:
                body = line[len(tag):].strip()
                pat, _, why = body.partition(" -- ")
                m = re.search(r"KD-\d+(?:-default)?", why)
                if m:
                    pats.append((pat.strip(), m.group(0) + " " + why.replace(m.group(0), "", 1).strip()))
    return pats


KD018 = "KD-018 WORKDIR on an existing directory: Docker writes an empty layer, ctrsp none (built-in rule, D-141)"
KD019 = "KD-019 ctrsp records ONBUILD in the history, Docker does not (built-in rule, D-141)"


def history_view(cfg):
    out = []
    for h in (cfg.get("history") or []):
        t = h.get("created_by") or ""
        if t.endswith(" # buildkit"):
            t = t[:-len(" # buildkit")]
        out.append((t, bool(h.get("empty_layer"))))
    return out


def compare_history(docker, ctrsp, diffs):
    """History entries and layer counts (D-141). Returns the number of KD-018 entries."""
    dh, ch = history_view(docker["config"]), history_view(ctrsp["config"])
    onb = [(t, e) for t, e in ch if t.startswith("ONBUILD ") and e]
    if onb:
        ch = [(t, e) for t, e in ch if not (t.startswith("ONBUILD ") and e)]
        for t, _ in onb:
            diffs.append({"key": "history.ctrsp-only:" + t, "docker": None, "ctrsp": t, "builtin_known": KD019})
    kd018 = 0
    if len(dh) != len(ch):
        diffs.append({"key": "history.count", "docker": len(dh), "ctrsp": len(ch)})
    else:
        for i, ((dt, de), (ct, ce)) in enumerate(zip(dh, ch)):
            if dt != ct:
                diffs.append({"key": "history.%d:created_by" % i, "docker": dt, "ctrsp": ct})
            elif de != ce:
                d = {"key": "history.%d:empty_layer" % i, "docker": de, "ctrsp": ce}
                if dt.startswith("WORKDIR ") and not de and ce:
                    d["builtin_known"] = KD018
                    kd018 += 1
                diffs.append(d)
    nd, nc = len(docker["layers"]), len(ctrsp["layers"])
    if nd - nc != kd018:
        diffs.append({"key": "layers.count", "docker": nd, "ctrsp": nc})
    elif kd018:
        diffs.append({"key": "layers.count", "docker": nd, "ctrsp": nc, "builtin_known": KD018})
    return kd018


def compare(docker, ctrsp, base_layers=None):
    diffs = []
    compare_history(docker, ctrsp, diffs)
    dc, cc = config_view(docker["config"]), config_view(ctrsp["config"])
    for k in sorted(set(dc) | set(cc)):
        if dc.get(k) != cc.get(k):
            diffs.append({"key": "config." + k, "docker": dc.get(k), "ctrsp": cc.get(k)})
    dd, cd = docker["diff_ids"], ctrsp["diff_ids"]
    n = 0
    if base_layers is None:
        while n < len(dd) and n < len(cd) and dd[n] == cd[n]:
            n += 1
    else:
        n = base_layers
    # MERGED VIEW: flatten ALL layers (base + added, whiteouts applied) of each image. A base directory that Docker re-emits in an added
    # layer with the same mode/owner is then not a difference (KD-010, cosmetic); one re-emitted with a different mode/owner still is.
    dfs = flatten(docker["root"], docker["layers"])
    cfs = flatten(ctrsp["root"], ctrsp["layers"])
    for p in sorted(set(dfs) | set(cfs)):
        if p not in cfs:
            diffs.append({"key": "fs.only-docker:" + p, "docker": dfs[p], "ctrsp": None})
        elif p not in dfs:
            diffs.append({"key": "fs.only-ctrsp:" + p, "docker": None, "ctrsp": cfs[p]})
        else:
            for attr in ("type", "mode", "uid", "gid", "size", "sha256", "link"):
                if dfs[p].get(attr) != cfs[p].get(attr):
                    diffs.append({"key": "fs.diff:%s:%s" % (p, attr), "docker": dfs[p].get(attr), "ctrsp": cfs[p].get(attr)})
    info = {"docker_layers": len(dd), "ctrsp_layers": len(cd), "shared_base_layers": n,
            "docker_new_layers": len(dd) - n, "ctrsp_new_layers": len(cd) - n,
            "docker_entries": len(dfs), "ctrsp_entries": len(cfs)}
    return diffs, info


def main(argv):
    args = argv[1:]
    if len(args) < 2:
        print(__doc__)
        return 2
    dpath, cpath = args[0], args[1]
    known_file = json_out = None
    base_layers = None
    mode = "inspect"
    i = 2
    while i < len(args):
        if args[i] == "--known":
            known_file = args[i + 1]
        elif args[i] == "--json":
            json_out = args[i + 1]
        elif args[i] == "--mode":
            mode = args[i + 1]
            if mode not in ("inspect", "default"):
                print("--mode must be inspect or default", file=sys.stderr)
                return 2
        elif args[i] == "--platform":
            parts = args[i + 1].split("/")
            if len(parts) not in (2, 3) or not all(parts):
                print("--platform must be os/arch[/variant]", file=sys.stderr)
                return 2
            global WANT
            WANT = (parts[0], parts[1], parts[2] if len(parts) == 3 else None)
        elif args[i] == "--base-layers":
            base_layers = int(args[i + 1])
        else:
            print("unknown argument", args[i], file=sys.stderr)
            return 2
        i += 2
    result = {"status": "ERROR", "diffs": [], "info": {}, "error": ""}
    code = 2
    with tempfile.TemporaryDirectory(prefix="conf-") as scratch:
        try:
            docker = load_image(dpath, scratch)
            ctrsp = load_image(cpath, scratch)
            diffs, info = compare(docker, ctrsp, base_layers)
            known = parse_known(known_file, mode)
            unlisted = 0
            for d in diffs:
                d["known"] = d.pop("builtin_known", None)
                if d["known"]:
                    continue
                for pat, why in known:
                    if fnmatch.fnmatchcase(d["key"], pat):
                        d["known"] = why or "listed"
                        break
                if d["known"] is None:
                    unlisted += 1
            result.update(status="FAIL" if unlisted else "PASS", diffs=diffs, info=info, error="")
            code = 1 if unlisted else 0
        except (ImageError, tarfile.TarError, OSError, KeyError, ValueError) as e:
            result["error"] = "%s: %s" % (type(e).__name__, e)
    if json_out:
        with open(json_out, "w", encoding="utf-8") as f:
            json.dump(result, f, indent=1, sort_keys=True)
    print(result["status"], json.dumps(result["info"], sort_keys=True))
    if result["error"]:
        print("  error:", result["error"])
    for d in result["diffs"]:
        tag = "known (%s)" % d["known"] if d["known"] else "UNLISTED"
        print("  %-9s %s  docker=%s  ctrsp=%s" % ("", d["key"], json.dumps(d["docker"], sort_keys=True), json.dumps(d["ctrsp"], sort_keys=True)), "[%s]" % tag)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv))
