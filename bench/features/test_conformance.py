#!/usr/bin/env python3
"""Self-test for conformance.py: synthetic OCI layouts (base layer + app layer) that must PASS or FAIL with a precise key.
Run: python3 bench/features/test_conformance.py   (stdlib unittest, no Docker needed)"""
import gzip
import hashlib
import io
import json
import os
import sys
import tarfile
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import conformance as C  # noqa: E402

BASE = [("bin", "dir", 0o755, 0, 0, None), ("bin/sh", "file", 0o755, 0, 0, b"sh")]


def app(**over):
    """The app layer; keyword overrides replace one entry by name."""
    ents = {
        "opt": ("dir", 0o755, 0, 0, None),
        "opt/a.txt": ("file", 0o644, 0, 0, b"hello"),
        "opt/l": ("sym", 0o777, 0, 0, "a.txt"),
        "opt/h": ("hard", 0o644, 0, 0, "opt/a.txt"),
    }
    for k, v in over.items():
        k = k.replace("__", "/")
        if v is None:
            ents.pop(k, None)
        else:
            ents[k] = v
    return [(n,) + e for n, e in ents.items()]


def blob(root, data):
    h = hashlib.sha256(data).hexdigest()
    os.makedirs(os.path.join(root, "blobs", "sha256"), exist_ok=True)
    with open(os.path.join(root, "blobs", "sha256", h), "wb") as f:
        f.write(data)
    return "sha256:" + h


def layer(entries):
    bio = io.BytesIO()
    with tarfile.open(fileobj=bio, mode="w") as tf:
        for name, kind, mode, uid, gid, data in entries:
            ti = tarfile.TarInfo(name)
            ti.mode, ti.uid, ti.gid = mode, uid, gid
            if kind == "dir":
                ti.type = tarfile.DIRTYPE
                tf.addfile(ti)
            elif kind == "sym":
                ti.type, ti.linkname = tarfile.SYMTYPE, data
                tf.addfile(ti)
            elif kind == "hard":
                ti.type, ti.linkname = tarfile.LNKTYPE, data
                tf.addfile(ti)
            else:
                ti.size = len(data)
                tf.addfile(ti, io.BytesIO(data))
    raw = bio.getvalue()
    return raw, gzip.compress(raw)


def image(root, layers, config=None, index=False):
    os.makedirs(root, exist_ok=True)
    lds, diffs = [], []
    for ents in layers:
        raw, gz = layer(ents)
        diffs.append("sha256:" + hashlib.sha256(raw).hexdigest())
        lds.append({"digest": blob(root, gz), "size": len(gz), "mediaType": "x"})
    cfg = {"architecture": "amd64", "os": "linux", "config": config or {"Env": ["A=1"], "Cmd": ["/bin/true"]},
           "rootfs": {"type": "layers", "diff_ids": diffs}}
    m = {"schemaVersion": 2, "config": {"digest": blob(root, json.dumps(cfg).encode()), "size": 1}, "layers": lds}
    top = {"digest": blob(root, json.dumps(m).encode()), "size": 1}
    if index:
        top = {"digest": blob(root, json.dumps({"manifests": [dict(top, platform={"os": "linux", "architecture": "amd64"})]}).encode()), "size": 1}
    with open(os.path.join(root, "index.json"), "w") as f:
        json.dump({"schemaVersion": 2, "manifests": [top]}, f)


class Conformance(unittest.TestCase):
    def run_pair(self, docker_layers, ctrsp_layers, dcfg=None, ccfg=None, known=None):
        with tempfile.TemporaryDirectory() as d:
            image(d + "/d", docker_layers, dcfg, index=True)  # docker output is an index, ctrsp's is a plain manifest
            image(d + "/c", ctrsp_layers, ccfg)
            kf = None
            if known:
                kf = d + "/F.md"
                with open(kf, "w") as f:
                    f.write(known)
            out = d + "/o.json"
            old = sys.stdout
            sys.stdout = io.StringIO()
            try:
                code = C.main(["x", d + "/d", d + "/c", "--json", out] + (["--known", kf] if kf else []))
            finally:
                sys.stdout = old
            with open(out) as f:
                return code, json.load(f)

    def keys(self, res):
        return sorted(x["key"] for x in res["diffs"] if not x.get("known"))

    def check_fail(self, key, **over):
        code, res = self.run_pair([BASE, app()], [BASE, app(**over)])
        self.assertEqual(code, 1, res)
        self.assertIn(key, self.keys(res))

    def test_identical_passes(self):
        code, res = self.run_pair([BASE, app()], [BASE, app()])
        self.assertEqual((code, res["status"], res["diffs"]), (0, "PASS", []))

    def test_layer_split_fails(self):  # D-141: the same files in a different number of layers is a difference
        a = app()
        code, res = self.run_pair([BASE, a[:2], a[2:]], [BASE, a])
        self.assertEqual(code, 1, res)
        self.assertIn("layers.count", self.keys(res))

    def hist(self, *entries):
        return [{"created_by": t, **({"empty_layer": True} if e else {})} for t, e in entries]

    def test_history_kd018_workdir_on_existing_dir(self):
        d = {"config": {"history": self.hist(("ADD rootfs /", False), ("WORKDIR /etc", False))}, "layers": [1, 2]}
        c = {"config": {"history": self.hist(("ADD rootfs /", False), ("WORKDIR /etc", True))}, "layers": [1]}
        diffs = []
        self.assertEqual(C.compare_history(d, c, diffs), 1)
        self.assertTrue(diffs and all(x.get("builtin_known", "").startswith("KD-018") for x in diffs), diffs)

    def test_history_buildkit_suffix_ignored(self):
        d = {"config": {"history": self.hist(("COPY a /a # buildkit", False), ("ENV A=1", True))}, "layers": [1]}
        c = {"config": {"history": self.hist(("COPY a /a", False), ("ENV A=1", True))}, "layers": [1]}
        diffs = []
        C.compare_history(d, c, diffs)
        self.assertEqual(diffs, [])

    def test_history_text_empty_flag_and_count_fail(self):
        base = ("COPY a /a", False)
        for dh, ch, key in [
            ([base, ("ENV A=1", True)], [base, ("ENV A=2", True)], "history.1:created_by"),
            ([base, ("ENV A=1", True)], [base, ("ENV A=1", False)], "history.1:empty_layer"),
            ([base, ("ENV A=1", True)], [base], "history.count"),
            ([base, ("COPY b /b", False)], [base, ("COPY b /b", True)], "history.1:empty_layer"),  # only WORKDIR may lose its layer
        ]:
            d = {"config": {"history": self.hist(*dh)}, "layers": [1] * sum(not e for _, e in dh)}
            c = {"config": {"history": self.hist(*ch)}, "layers": [1] * sum(not e for _, e in ch)}
            diffs = []
            C.compare_history(d, c, diffs)
            unknown = [x["key"] for x in diffs if not x.get("builtin_known")]
            self.assertIn(key, unknown, (dh, ch, diffs))

    def test_history_kd019_onbuild_entries(self):
        d = {"config": {"history": self.hist(("COPY a /a", False), ("CMD x", True))}, "layers": [1]}
        c = {"config": {"history": self.hist(("COPY a /a", False), ("ONBUILD COPY x /x", True), ("CMD x", True))}, "layers": [1]}
        diffs = []
        C.compare_history(d, c, diffs)
        self.assertTrue(diffs and all(x.get("builtin_known", "").startswith("KD-019") for x in diffs), diffs)
        c2 = {"config": {"history": self.hist(("COPY a /a", False), ("ONBUILD COPY x /x", False), ("CMD x", True))}, "layers": [1, 2]}
        diffs = []
        C.compare_history(d, c2, diffs)  # an ONBUILD entry with a layer is not covered
        self.assertTrue([x for x in diffs if not x.get("builtin_known")], diffs)

    def test_kd018_needs_matching_layer_count(self):
        d = {"config": {"history": self.hist(("WORKDIR /etc", False))}, "layers": [1, 2]}  # one layer too many
        c = {"config": {"history": self.hist(("WORKDIR /etc", True))}, "layers": []}
        diffs = []
        C.compare_history(d, c, diffs)
        self.assertIn("layers.count", [x["key"] for x in diffs if not x.get("builtin_known")])

    def test_mode(self):
        self.check_fail("fs.diff:/opt/a.txt:mode", opt__a_txt=None, **{"opt__a.txt": ("file", 0o600, 0, 0, b"hello")})

    def test_uid(self):
        self.check_fail("fs.diff:/opt/a.txt:uid", **{"opt__a.txt": ("file", 0o644, 1000, 0, b"hello")})

    def test_gid(self):
        self.check_fail("fs.diff:/opt/a.txt:gid", **{"opt__a.txt": ("file", 0o644, 0, 1000, b"hello")})

    def test_content(self):
        self.check_fail("fs.diff:/opt/a.txt:sha256", **{"opt__a.txt": ("file", 0o644, 0, 0, b"HELLO")})

    def test_missing_file(self):
        self.check_fail("fs.only-docker:/opt/a.txt", **{"opt__a.txt": None})

    def test_extra_file(self):
        self.check_fail("fs.only-ctrsp:/opt/extra", **{"opt__extra": ("file", 0o644, 0, 0, b"x")})

    def test_symlink_target(self):
        self.check_fail("fs.diff:/opt/l:link", **{"opt__l": ("sym", 0o777, 0, 0, "other.txt")})

    def test_hardlink_target_and_type(self):
        self.check_fail("fs.diff:/opt/h:link", **{"opt__h": ("hard", 0o644, 0, 0, "opt/other")})
        self.check_fail("fs.diff:/opt/h:type", **{"opt__h": ("file", 0o644, 0, 0, b"hello")})

    def test_env(self):
        code, res = self.run_pair([BASE, app()], [BASE, app()], ccfg={"Env": ["A=2"], "Cmd": ["/bin/true"]})
        self.assertEqual(code, 1)
        self.assertIn("config.Env", self.keys(res))

    def test_cmd(self):
        code, res = self.run_pair([BASE, app()], [BASE, app()], ccfg={"Env": ["A=1"], "Cmd": ["/bin/false"]})
        self.assertEqual(code, 1)
        self.assertIn("config.Cmd", self.keys(res))

    def test_author_is_compared(self):  # MAINTAINER sets the top-level config "author"
        d = {"architecture": "amd64", "os": "linux", "author": "Jane", "config": {}}
        self.assertNotEqual(C.config_view(d), C.config_view(dict(d, author="John")))
        self.assertEqual(C.config_view(dict(d, author="")), C.config_view({k: v for k, v in d.items() if k != "author"}))

    def test_empty_values_are_equal(self):
        code, res = self.run_pair([BASE, app()], [BASE, app()], dcfg={"Env": ["A=1"], "Cmd": ["/bin/true"], "Labels": {}},
                                  ccfg={"Env": ["A=1"], "Cmd": ["/bin/true"], "Volumes": None})
        self.assertEqual(code, 0, res)

    def test_known_needs_deviation_id(self):
        mode = {"opt__a.txt": ("file", 0o600, 0, 0, b"hello")}
        code, res = self.run_pair([BASE, app()], [BASE, app(**mode)], known="KNOWN: fs.diff:/opt/a.txt:mode -- KD-001 test\n")
        self.assertEqual(code, 0, res)
        self.assertTrue(res["diffs"][0]["known"].startswith("KD-001"))
        code, res = self.run_pair([BASE, app()], [BASE, app(**mode)], known="KNOWN: fs.diff:/opt/a.txt:mode -- because\n")
        self.assertEqual(code, 1, res)

    def test_known_suppresses_only_its_key(self):
        over = {"opt__a.txt": ("file", 0o600, 1000, 0, b"hello")}
        code, res = self.run_pair([BASE, app()], [BASE, app(**over)], known="KNOWN: fs.diff:/opt/a.txt:mode -- KD-001 test\n")
        self.assertEqual(code, 1)
        self.assertEqual(self.keys(res), ["fs.diff:/opt/a.txt:uid"])

    def test_unreadable_image_is_error(self):
        with tempfile.TemporaryDirectory() as d:
            old = sys.stdout
            sys.stdout = io.StringIO()
            try:
                code = C.main(["x", d + "/nope", d + "/nope2"])
            finally:
                sys.stdout = old
            self.assertEqual(code, 2)


class MergedView(Conformance):
    def test_reemitted_identical_base_dir_passes(self):  # KD-010: Docker re-emits /bin (same mode/owner as the base), ctrsp does not
        code, res = self.run_pair([BASE, [("bin", "dir", 0o755, 0, 0, None)] + app()], [BASE, app()])
        self.assertEqual((code, res["diffs"]), (0, []))

    def test_reemitted_base_dir_with_other_mode_fails(self):
        code, res = self.run_pair([BASE, [("bin", "dir", 0o700, 0, 0, None)] + app()], [BASE, app()])
        self.assertEqual(code, 1)
        self.assertIn("fs.diff:/bin:mode", self.keys(res))

    def test_reemitted_base_dir_with_other_owner_fails(self):
        code, res = self.run_pair([BASE, app()], [BASE, [("bin", "dir", 0o755, 1000, 0, None)] + app()])
        self.assertEqual(code, 1)
        self.assertIn("fs.diff:/bin:uid", self.keys(res))

    def test_whiteout_applied_on_both_sides(self):
        wh = [("bin/.wh.sh", "file", 0o644, 0, 0, b"")]
        code, res = self.run_pair([BASE, wh + app()], [BASE, wh + app()])
        self.assertEqual(code, 0, res)
        code, res = self.run_pair([BASE, wh + app()], [BASE, app()])  # ctrsp forgot to delete /bin/sh
        self.assertEqual(code, 1)
        self.assertIn("fs.only-ctrsp:/bin/sh", self.keys(res))

    def test_tar_input_works(self):
        with tempfile.TemporaryDirectory() as d:
            image(d + "/d", [BASE, app()], index=True)
            image(d + "/c", [BASE, app()])
            with tarfile.open(d + "/d.tar", "w") as tf:
                tf.add(d + "/d", arcname=".")
            old = sys.stdout
            sys.stdout = io.StringIO()
            try:
                code = C.main(["x", d + "/d.tar", d + "/c"])
            finally:
                sys.stdout = old
            self.assertEqual(code, 0)


class Pullback(unittest.TestCase):
    def run_cmp(self, a_index, b_index):
        import pullback as P
        with tempfile.TemporaryDirectory() as d:
            image(d + "/a", [BASE, app()], index=a_index)
            image(d + "/b", [BASE, app()], index=b_index)
            old = sys.stdout
            sys.stdout = io.StringIO()
            try:
                P.main(["x", d + "/a", d + "/b"])
                return sys.stdout.getvalue().strip()
            finally:
                sys.stdout = old

    def test_identical_is_strict_equal(self):
        self.assertEqual(self.run_cmp(False, False), "diffids=eq config=eq manifest=eq")

    def test_wrapper_difference_is_manifest_only(self):  # same layers and config, different manifest bytes/format
        self.assertEqual(self.run_cmp(True, False), "diffids=eq config=eq manifest=diff")


class KnownDefault(unittest.TestCase):
    def test_known_default_applies_only_in_default_mode(self):
        with tempfile.TemporaryDirectory() as d:
            f = os.path.join(d, "FEATURE.md")
            open(f, "w", encoding="utf-8").write(
                "KNOWN: fs.diff:/a:mode -- KD-001 x\n"
                "KNOWN-DEFAULT: fs.only-docker:/opt -- KD-002-default no parent entries over a registry base\n"
                "KNOWN-DEFAULT: fs.only-docker:/bad -- no id here\n")
            inspect = C.parse_known(f)
            default = C.parse_known(f, "default")
            self.assertEqual([p for p, _ in inspect], ["fs.diff:/a:mode"])
            self.assertEqual([p for p, _ in default], ["fs.diff:/a:mode", "fs.only-docker:/opt"])
            self.assertTrue(default[1][1].startswith("KD-002-default"))


if __name__ == "__main__":
    unittest.main()
