package main

import (
	"archive/tar"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// D-025: base-aware directory entries wired into 'ctrsp build'.

func inspectBase(t *testing.T) string {
	return layoutBase(t, []tar.Header{
		{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0o755},
		{Typeflag: tar.TypeDir, Name: "opt/", Mode: 0o755},
		{Typeflag: tar.TypeDir, Name: "tmp/", Mode: 0o1777},
		{Typeflag: tar.TypeReg, Name: "etc/os-release", Mode: 0o644},
	})
}

func TestWorkdirCreatesDirectoryOverRealBase(t *testing.T) {
	base := inspectBase(t)
	files := map[string]string{"a.txt": "A"}
	// absent: parents and the directory are created root:root 0755, in a layer of their own
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nWORKDIR /srv/app\nCOPY a.txt .\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if n := nLayers(t, img); n != 3 {
		t.Fatalf("want base + WORKDIR + COPY layers, got %d", n)
	}
	wl := msLayer(t, img, 1)
	if msNames(wl) != "srv/ srv/app/" {
		t.Errorf("WORKDIR layer: %s", msNames(wl))
	}
	for _, e := range wl {
		if e.hdr.Mode != 0o755 || e.hdr.Uid != 0 || e.hdr.Gid != 0 {
			t.Errorf("%s: %o %d:%d", e.hdr.Name, e.hdr.Mode, e.hdr.Uid, e.hdr.Gid)
		}
	}
	if got := msNames(msLayer(t, img, 2)); got != "srv/app/a.txt" {
		t.Errorf("COPY layer: %s", got)
	}
	// existing directory: nothing is emitted, its metadata (1777) is never touched
	code, _, errs, lay = msBuild(t, "FROM "+base+"\nWORKDIR /tmp\nCOPY a.txt .\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img = msImage(t, lay)
	if n := nLayers(t, img); n != 2 {
		t.Errorf("WORKDIR on an existing directory must add no layer, got %d layers", n)
	}
	// --no-inspect-base: documented loss of fidelity, no WORKDIR layer, config still set
	code, _, errs, lay = msBuild(t, "FROM "+base+"\nWORKDIR /srv/app\nCOPY a.txt .\n", files, "--no-inspect-base")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img = msImage(t, lay)
	if n := nLayers(t, img); n != 2 {
		t.Errorf("--no-inspect-base: want base + COPY, got %d", n)
	}
	if cf, _ := img.ConfigFile(); cf.Config.WorkingDir != "/srv/app" {
		t.Errorf("WorkingDir %q", cf.Config.WorkingDir)
	}
}

func TestWorkdirOverScratchAndScratchConfig(t *testing.T) {
	code, _, errs, lay := msBuild(t, "FROM scratch\nWORKDIR /w/x\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if got := msNames(msLayer(t, img, 0)); got != "w/ w/x/" {
		t.Errorf("scratch WORKDIR layer: %s", got)
	}
	cf, _ := img.ConfigFile()
	if cf.OS != "linux" || cf.Architecture != "amd64" || len(cf.Config.Env) != 1 || !strings.HasPrefix(cf.Config.Env[0], "PATH=") {
		t.Errorf("scratch config: %+v", cf)
	}
	// --no-inspect-base does not matter for scratch: there is nothing to inspect
	code, _, errs, lay = msBuild(t, "FROM scratch\nWORKDIR /w/x\n", nil, "--no-inspect-base", "--platform", "linux/arm64")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img = msImage(t, lay)
	if got := msNames(msLayer(t, img, 0)); got != "w/ w/x/" {
		t.Errorf("scratch WORKDIR layer with --no-inspect-base: %s", got)
	}
	if cf, _ := img.ConfigFile(); cf.Architecture != "arm64" {
		t.Errorf("--platform not honoured for scratch: %q", cf.Architecture)
	}
}

func TestCopyEmitsMissingParentsOnlyOverRealBase(t *testing.T) {
	base := inspectBase(t)
	files := map[string]string{"a.txt": "A"}
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nCOPY a.txt /opt/new/deep/a.txt\nCOPY a.txt /tmp/x\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if got := msNames(msLayer(t, img, 1)); got != "opt/new/ opt/new/deep/ opt/new/deep/a.txt" {
		t.Errorf("missing parents are created, /opt is not: %s", got)
	}
	if got := msNames(msLayer(t, img, 2)); got != "tmp/x" {
		t.Errorf("/tmp (1777) must not be emitted: %s", got)
	}
	// a file over an existing base directory fails loudly
	code, _, errs, _ = msBuild(t, "FROM "+base+"\nCOPY a.txt /opt\n", files)
	if code == 0 || !strings.Contains(errs, "directory in the base") {
		t.Errorf("exit %d: %s", code, errs)
	}
	// same without inspection: no parents, as in D-021
	code, _, errs, lay = msBuild(t, "FROM "+base+"\nCOPY a.txt /opt/new/deep/a.txt\n", files, "--no-inspect-base")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := msNames(msLayer(t, msImage(t, lay), 1)); got != "opt/new/deep/a.txt" {
		t.Errorf("--no-inspect-base: %s", got)
	}
}

func TestCopyFromInspectsBase(t *testing.T) {
	base := inspectBase(t)
	df := "FROM scratch AS s\nCOPY app /app\nFROM " + base + "\nCOPY --from=s /app /opt/app\nCOPY --from=s /app /opt\n"
	code, _, errs, lay := msBuild(t, df, map[string]string{"app/x.txt": "x"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if got := msNames(msLayer(t, img, 1)); got != "opt/app/ opt/app/x.txt" {
		t.Errorf("new destination dir is emitted, /opt is not: %s", got)
	}
	if got := msNames(msLayer(t, img, 2)); got != "opt/x.txt" {
		t.Errorf("existing destination dir /opt is left alone: %s", got)
	}
}

func TestNormalizeModesFlag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source mode bits are synthetic on Windows (always normalised)")
	}
	setup := func(ctx string) {
		os.WriteFile(filepath.Join(ctx, "priv"), []byte("p"), 0o644)
		os.Chmod(filepath.Join(ctx, "priv"), 0o600)
		os.WriteFile(filepath.Join(ctx, "run"), []byte("r"), 0o644)
		os.Chmod(filepath.Join(ctx, "run"), 0o750)
		os.Chmod(filepath.Join(ctx, "sub"), 0o700)
	}
	const df = "FROM scratch\nCOPY priv run /d/\nCOPY sub /s\n"
	build := func(extra ...string) map[string]int64 {
		t.Helper()
		ctx := t.TempDir()
		for _, f := range []string{"sub"} {
			os.MkdirAll(filepath.Join(ctx, f), 0o755)
		}
		os.WriteFile(filepath.Join(ctx, "sub", "x"), []byte("x"), 0o644)
		setup(ctx)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		lay := filepath.Join(t.TempDir(), "out")
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, extra...)
		var out, errb strings.Builder
		if c := run(args, &out, &errb); c != 0 {
			t.Fatalf("exit %d %s", c, errb.String())
		}
		got := map[string]int64{}
		img := msImage(t, lay)
		for i := 0; i < 2; i++ {
			for _, e := range msLayer(t, img, i) {
				got[e.hdr.Name] = e.hdr.Mode
			}
		}
		return got
	}
	def := build()
	if def["d/priv"] != 0o600 || def["d/run"] != 0o750 || def["s/"] != 0o755 {
		t.Errorf("default preserves file modes; the created destination dir is 0755 (D-027): %o %o %o", def["d/priv"], def["d/run"], def["s/"])
	}
	norm := build("--normalize-modes")
	if norm["d/priv"] != 0o644 || norm["d/run"] != 0o755 || norm["s/"] != 0o755 || norm["s/x"] != 0o644 {
		t.Errorf("--normalize-modes: %o %o %o %o", norm["d/priv"], norm["d/run"], norm["s/"], norm["s/x"])
	}
}
