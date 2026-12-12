#!/usr/bin/env python3
"""Self-test for the gate harness helpers that run without Docker: regcount.py (request counting), report.py (new TSV columns, cross scenario,
refusal fixtures, crane control) and bench/v2/analyze.py reading the gate TSV with the extra columns. Run: python3 bench/features/test_harness.py"""
import io
import os
import subprocess
import sys
import shutil
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import regcount as R  # noqa: E402

LOG = """\
172.17.0.1 - - [05/Nov/2026:10:00:00 +0000] "GET /v2/ HTTP/1.1" 200 2 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:01 +0000] "HEAD /v2/gate/a/blobs/sha256:aaa HTTP/1.1" 404 0 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:01 +0000] "POST /v2/gate/a/blobs/uploads/ HTTP/1.1" 202 0 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:02 +0000] "PATCH /v2/gate/a/blobs/uploads/uuid HTTP/1.1" 202 0 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:02 +0000] "PUT /v2/gate/a/blobs/uploads/uuid?digest=sha256:aaa HTTP/1.1" 201 0 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:03 +0000] "POST /v2/gate/a/blobs/uploads/?from=mirror%2Falpine&mount=sha256:bbb HTTP/1.1" 201 0 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:03 +0000] "GET /v2/mirror/alpine/blobs/sha256:bbb HTTP/1.1" 200 3658802 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:04 +0000] "GET /v2/mirror/alpine/manifests/sha256:ccc HTTP/1.1" 200 400 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:04 +0000] "HEAD /v2/mirror/alpine/manifests/sha256:ccc HTTP/1.1" 200 400 "" "x"
172.17.0.1 - - [05/Nov/2026:10:00:05 +0000] "PUT /v2/gate/a/manifests/latest HTTP/1.1" 201 0 "" "x"
time="2026-11-05T10:00:05Z" level=info msg="response completed"
"""


class RegCount(unittest.TestCase):
    def test_counts(self):
        c = R.count(LOG.splitlines())
        self.assertEqual((c["blob_head"], c["blob_post"], c["blob_patch"], c["blob_put"], c["blob_up"], c["blob_mount"]), (1, 2, 1, 1, 3, 1))   # 2 POSTs, one of them a successful mount -> 3 upload ops: POST + PATCH + PUT
        self.assertEqual((c["blob_get"], c["man_get"], c["man_head"], c["man_put"], c["other"]), (1, 1, 1, 1, 0))

    def test_refused_mount_counts_as_upload(self):
        c = R.count(['1.2.3.4 - - [d] "POST /v2/r/blobs/uploads/?from=a&mount=sha256:x HTTP/1.1" 202 0 "" "x"'])
        self.assertEqual((c["blob_mount"], c["blob_up"]), (0, 1))

    def test_empty_and_noise(self):
        c = R.count(["", "not a request line", 'time="x" level=info'])
        self.assertTrue(all(v == 0 for v in c.values()))
        self.assertEqual(R.format_counts(c).count("="), len(R.KEYS))

    def test_format_roundtrip(self):
        import report as P
        d = P.parse_reqs(R.format_counts(R.count(LOG.splitlines())))
        self.assertEqual(d["blob_up"], 3)
        self.assertIsNone(P.parse_reqs("-"))


def tsv(path, rows):
    with open(path, "w", encoding="utf-8") as f:
        for r in rows:
            f.write("\t".join(str(x) for x in r) + "\n")


class Report(unittest.TestCase):
    def mk(self, speed_dir, cols):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        os.makedirs(os.path.join(d, speed_dir))
        os.makedirs(os.path.join(d, "conformance"))
        rows = []
        for t, b, extra in (("ctrsp", 0.2, [60000, 52000000, 100, 0, 0, "blob_up=6,blob_get=0,blob_head=2", "-"]),
                            ("ctrsp-inspect", 0.3, [60000, 52000000, 4000000, 0, 0, "blob_up=6,blob_get=1,blob_head=2", "-"]),
                            ("docker-cold", 1.6, [60000, 52000000, 8000000, 0, 0, "blob_up=6,blob_get=2,blob_head=2", "-"]),
                            ("docker-nocache", 0.5, [60000, 52000000, 4000000, 0, 0, "blob_up=6,blob_get=1,blob_head=2", "-"]),
                            ("crane", 0.25, [60000, 52000000, 100, 0, 0, "blob_up=6,blob_get=0,blob_head=2", "-"])):
            for i in range(1, 6):
                rows.append(["main", i, 1, t, "%.3f" % (b + i * 0.01), 0] + extra[:cols])
        tsv(os.path.join(d, speed_dir, "f.tsv"), rows)
        return d

    def run_report(self, d, *extra):
        r = subprocess.run([sys.executable, os.path.join(HERE, "report.py"), d, os.path.join(HERE, "..", "..", "testdata", "features")] + list(extra),
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        return r.stdout

    def test_new_columns(self):
        out = self.run_report(self.mk("speed", 7))
        self.assertIn("52.0 up/0.0 down", out)           # ctrsp: uploaded 52 MB, downloaded ~0
        self.assertIn("52.0 up/4.0 down", out)           # inspect / nocache downloads
        self.assertIn("6/0/2", out)                      # request table: 6 upload ops, 0 GETs, 2 HEADs
        self.assertIn("crane (control, not in the verdict)", out)
        self.assertIn("FASTER", out)

    def test_old_six_column_file_still_reads(self):
        out = self.run_report(self.mk("speed", 0))
        self.assertIn("FASTER", out)
        self.assertIn("n/a", out)

    def test_cross_scenario_flags(self):
        d = self.mk("speed-cross", 7)
        out = self.run_report(d, "--speed", "speed-cross", "--out", "GATE-cross.md")
        self.assertIn("cross-registry", out)
        self.assertTrue(os.path.isfile(os.path.join(d, "GATE-cross.md")))
        self.assertFalse(os.path.isfile(os.path.join(d, "GATE.md")))

    def test_refusal_fixture_has_no_timing(self):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        os.makedirs(os.path.join(d, "conformance"))
        os.makedirs(os.path.join(d, "speed"))
        with open(os.path.join(d, "conformance", "r.json"), "w") as f:
            f.write('{"status":"REFUSED","diffs":[],"info":{},"error":"ctrsp refused as declared"}')
        out = self.run_report(d)
        self.assertIn("REFUSED as declared", out)
        self.assertIn("n/a (refusal fixture", out)


class RerunList(unittest.TestCase):
    def test_features_without_main_rows_are_not_rerun(self):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        os.makedirs(os.path.join(d, "conformance"))
        os.makedirs(os.path.join(d, "speed"))
        with open(os.path.join(d, "conformance", "r.json"), "w") as f:
            f.write('{"status":"REFUSED","diffs":[],"info":{},"error":"x"}')
        r = subprocess.run([sys.executable, os.path.join(HERE, "report.py"), "--rerun-list", d], capture_output=True, text=True)
        self.assertEqual(r.stdout.strip(), "")

    def test_slower_feature_is_rerun(self):
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        os.makedirs(os.path.join(d, "speed"))
        rows = []
        for t, b in (("ctrsp", 2.0), ("docker-cold", 1.0), ("docker-nocache", 1.0)):
            for i in range(1, 4):
                rows.append(["main", i, 1, t, "%.3f" % (b + i * 0.01), 0])
        tsv(os.path.join(d, "speed", "slow.tsv"), rows)
        r = subprocess.run([sys.executable, os.path.join(HERE, "report.py"), "--rerun-list", d], capture_output=True, text=True)
        self.assertEqual(r.stdout.strip(), "slow")


class Analyze(unittest.TestCase):
    def test_gate_tsv_with_extra_columns_and_cross_dir(self):
        a = os.path.join(HERE, "..", "v2")
        sys.path.insert(0, a)
        import analyze as A
        d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, d)
        for sd in ("speed", "speed-cross"):
            os.makedirs(os.path.join(d, sd))
            rows = []
            for t, b in (("ctrsp", 0.2), ("docker-nocache", 0.5), ("crane", 0.25)):
                for i in range(1, 11):
                    rows.append(["main", i, 1, t, "%.3f" % (b + i * 0.001), 0, 1, 2, 3, 4, 5, "blob_up=1", "-"])
            tsv(os.path.join(d, sd, "f.tsv"), rows)
        series = {}
        for sd in ("speed", "speed-cross"):
            A.read_gate_tsv(os.path.join(d, sd, "f.tsv"), series)
        keys = {k[2] for k in series}
        self.assertEqual(keys, {"cold", "cold-xreg"})
        self.assertEqual(len([k for k in series if k[4] == "crane"]), 2)
        _rows, ratios = A.analyse(series, "ctrsp", A.Boot(200, 1, False))
        others = {r["other"]: r["verdict"] for r in ratios if r["mode"] == "cold"}
        self.assertEqual(others["crane"], "control (no verdict)")
        self.assertNotEqual(others["docker-nocache"], "control (no verdict)")


if __name__ == "__main__":
    unittest.main()
