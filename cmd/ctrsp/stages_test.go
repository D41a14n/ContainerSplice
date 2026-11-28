package main

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

type msFile struct {
	hdr  tar.Header
	body string
}

// msBuild runs "ctrsp build" on a context made of files. Returns exit code, stdout, stderr, layout dir.
func msBuild(t *testing.T, df string, files map[string]string, extra ...string) (int, string, string, string) {
	t.Helper()
	ctx := t.TempDir()
	for n, c := range files {
		p := filepath.Join(ctx, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, extra...)
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, strings.TrimSpace(out.String()), errb.String(), lay
}

func msImage(t *testing.T, lay string) v1.Image {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// msLayer returns the entries of layer i (0 = first).
func msLayer(t *testing.T, img v1.Image, i int) []msFile {
	t.Helper()
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	if i >= len(ls) {
		t.Fatalf("image has %d layers, want index %d", len(ls), i)
	}
	rc, err := ls[i].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var out []msFile
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out = append(out, msFile{*h, string(b)})
	}
}

func msNames(es []msFile) string {
	var n []string
	for _, e := range es {
		n = append(n, e.hdr.Name)
	}
	return strings.Join(n, " ")
}

func msFind(es []msFile, n string) *msFile {
	for i := range es {
		if es[i].hdr.Name == n {
			return &es[i]
		}
	}
	return nil
}

func nLayers(t *testing.T, img v1.Image) int {
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	return len(ls)
}

func TestCopyFromStage(t *testing.T) {
	files := map[string]string{"a.txt": "hello\n", "tool.sh": "#!x\n"}
	df := "FROM scratch AS build\nCOPY a.txt /out/a.txt\nCOPY --chmod=0755 tool.sh /out/bin/tool\nCOPY --chown=7:8 a.txt /out/owned\n" +
		"FROM scratch\nENV K=v\nCOPY --from=build /out/ /app/\nCOPY --from=0 /out/a.txt /single.txt\nCOPY --from=BUILD --chown=1:2 /out/bin /out/a.txt /multi/\n"
	code, d, errs, lay := msBuild(t, df, files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if n := nLayers(t, img); n != 3 {
		t.Fatalf("want 3 layers (the build stage's layers are not part of the output), got %d", n)
	}
	l0 := msLayer(t, img, 0)
	if msNames(l0) != "app/ app/a.txt app/bin/ app/bin/tool app/owned" {
		t.Errorf("layer 0: %s", msNames(l0))
	}
	if e := msFind(l0, "app/bin/tool"); e.hdr.Mode != 0o755 || e.body != "#!x\n" {
		t.Errorf("tool: %+v", e)
	}
	if e := msFind(l0, "app/owned"); e.hdr.Uid != 7 || e.hdr.Gid != 8 || e.body != "hello\n" {
		t.Errorf("source owner must be kept: %+v", e)
	}
	if e := msFind(l0, "app/a.txt"); e.hdr.Mode != 0o644 || e.hdr.Uid != 0 {
		t.Errorf("a.txt: %+v", e.hdr)
	}
	l1 := msLayer(t, img, 1)
	if msNames(l1) != "single.txt" || l1[0].body != "hello\n" {
		t.Errorf("layer 1: %+v", l1)
	}
	l2 := msLayer(t, img, 2)
	// /out/bin is a directory: its contents go into multi/; /out/a.txt goes inside multi/
	if msNames(l2) != "multi/ multi/a.txt multi/tool" {
		t.Errorf("layer 2: %s", msNames(l2))
	}
	if e := msFind(l2, "multi/tool"); e == nil || e.hdr.Uid != 1 || e.hdr.Gid != 2 {
		t.Errorf("--chown overrides owners: %+v", l2)
	}
	cf, _ := img.ConfigFile()
	if len(cf.Config.Env) != 2 || cf.Config.Env[1] != "K=v" {
		t.Errorf("env of the output stage only: %v", cf.Config.Env)
	}
	if d == "" {
		t.Error("no digest printed")
	}
}

func TestCopyFromReproducible(t *testing.T) {
	files := map[string]string{"a.txt": "hello\n", "d/b.txt": "b"}
	df := "FROM scratch AS build\nCOPY d /d/\nCOPY a.txt /a.txt\nFROM scratch\nCOPY --from=build / /root/\n"
	c1, d1, e1, _ := msBuild(t, df, files)
	c2, d2, _, _ := msBuild(t, df, files)
	if c1 != 0 || c2 != 0 || d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("not reproducible: %d %q %d %q %s", c1, d1, c2, d2, e1)
	}
}

func TestStageAsBaseInheritsConfig(t *testing.T) {
	files := map[string]string{"a.txt": "A", "b.txt": "B"}
	df := "FROM scratch AS base\nCOPY a.txt /base/a.txt\nENV FROM_BASE=1 PATHX=/x\nWORKDIR /w\nLABEL l=1\nUSER 5\nEXPOSE 80\nENTRYPOINT [\"/e\"]\nCMD [\"c\"]\n" +
		"FROM base AS mid\nENV PATHX=/y\nCOPY b.txt rel.txt\n" +
		"FROM mid\nCOPY --from=base /base/a.txt .\nCOPY --from=mid w/rel.txt /again.txt\nCMD [\"override\"]\n"
	code, _, errs, lay := msBuild(t, df, files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if n := nLayers(t, img); n != 5 {
		t.Fatalf("want 5 layers (base, WORKDIR w/, rel.txt, a.txt, again.txt), got %d", n)
	}
	cf, _ := img.ConfigFile()
	c := cf.Config
	if c.WorkingDir != "/w" || c.User != "5" || c.Labels["l"] != "1" || len(c.Entrypoint) != 1 || c.Entrypoint[0] != "/e" ||
		len(c.Cmd) != 1 || c.Cmd[0] != "override" || len(c.Env) != 3 || c.Env[2] != "PATHX=/y" {
		t.Errorf("config: %+v", c)
	}
	// relative destinations use the WORKDIR inherited from the base stage
	if got := msNames(msLayer(t, img, 1)); got != "w/" {
		t.Errorf("WORKDIR layer: %s", got)
	}
	if got := msNames(msLayer(t, img, 2)); got != "w/rel.txt" {
		t.Errorf("layer 2: %s", got)
	}
	if got := msNames(msLayer(t, img, 3)); got != "w/a.txt" {
		t.Errorf("layer 3: %s", got)
	}
	if got := msNames(msLayer(t, img, 4)); got != "again.txt" {
		t.Errorf("layer 4: %s", got)
	}
}

func TestUnreferencedStagesAreSkipped(t *testing.T) {
	// stage 0 would fail ("missing" does not exist) but nothing uses it
	df := "FROM scratch AS unused\nCOPY missing /x\nFROM scratch AS b\nCOPY a.txt /a\nFROM scratch\nCOPY a.txt /z\nFROM scratch AS tail\nCOPY missing /y\n"
	// the last stage ("tail") IS the output and needs "missing": the build must fail
	code, _, errs, lay := msBuild(t, df, map[string]string{"a.txt": "A"})
	if code != 1 || !strings.Contains(errs, "missing") || !strings.Contains(errs, "stage 3 (tail)") {
		t.Errorf("exit %d: %s", code, errs)
	}
	df2 := "FROM scratch AS unused\nCOPY missing /x\nFROM scratch AS b\nCOPY a.txt /a\nFROM scratch\nCOPY --from=b /a /z\n"
	code, _, errs, lay = msBuild(t, df2, map[string]string{"a.txt": "A"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if n := nLayers(t, msImage(t, lay)); n != 1 {
		t.Errorf("layers: %d", n)
	}
	// referenced stages that fail are reported with their stage
	df3 := "FROM scratch AS unused\nCOPY missing /x\nFROM scratch\nCOPY --from=unused /x /z\n"
	code, _, errs, _ = msBuild(t, df3, nil)
	if code != 1 || !strings.Contains(errs, "stage 0 (unused)") {
		t.Errorf("exit %d: %s", code, errs)
	}
}

func TestBuildStagesTarget(t *testing.T) {
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a"), []byte("A"), 0o644)
	df := "FROM scratch AS one\nCOPY a /1\nFROM scratch AS two\nCOPY a /2\nFROM scratch AS three\nCOPY missing /3\n"
	plan, err := dockerfile.Parse(strings.NewReader(df))
	if err != nil {
		t.Fatal(err)
	}
	img, err := buildStages(plan, ctx, nil, image.RemoteOptions{}, buildOpts{}, "two")
	if err != nil {
		t.Fatal(err)
	}
	defer image.Release(img)
	if got := msNames(msLayer(t, img, 0)); got != "2" {
		t.Errorf("target two: %s", got)
	}
	if _, err := buildStages(plan, ctx, nil, image.RemoteOptions{}, buildOpts{}, "nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown target: %v", err)
	}
	if _, err := buildStages(plan, ctx, nil, image.RemoteOptions{}, buildOpts{}, ""); err == nil {
		t.Error("default target is the last stage, which fails")
	}
}

func TestCopyFromFailsLoudly(t *testing.T) {
	pre := "FROM scratch AS s\nCOPY a.txt /d/a.txt\nFROM scratch\n"
	tests := map[string]string{
		pre + "COPY --from=s /d/* /x/\n":                 "wildcard",
		pre + "COPY --from=s /d/nope /x\n":               "nope",
		pre + "COPY --from=s --chown=bob /d /x\n":        "numeric",
		pre + "COPY --from=s --chmod=0755 /d /x/\n":      "directory",
		pre + "COPY --from=s --chmod=4755 /d/a.txt /x\n": "setuid",
		pre + "COPY --from=s /d/a.txt /d /x\n":           "several sources",
		pre + "COPY --from=s --parents /d/a.txt /x/\n":   "not wired",
		pre + "COPY --from=1 /d /x\n":                    "not defined before",
		pre + "COPY --from=s <<EOF /x\nhi\nEOF\n":        "",
	}
	for df, want := range tests {
		code, _, errs, _ := msBuild(t, df, map[string]string{"a.txt": "A"})
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %s (want %q)", df, code, errs, want)
		}
	}
}

func TestCopyFromNeverLeaksTempFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	df := "FROM scratch AS a\nCOPY a.txt /a\nFROM a AS b\nCOPY a.txt /b\nFROM scratch\nCOPY --from=b / /r/\nCOPY --from=a /a /a2\n"
	code, _, errs, _ := msBuild(t, df, map[string]string{"a.txt": "A"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 0 {
		var n []string
		for _, e := range left {
			n = append(n, e.Name())
		}
		t.Errorf("temp files left behind: %v", n)
	}
	// and after a failed build too
	code, _, _, _ = msBuild(t, "FROM scratch AS a\nCOPY a.txt /a\nFROM scratch\nCOPY --from=a /a /ok\nCOPY --from=a /nope /x\n", map[string]string{"a.txt": "A"})
	if code == 0 {
		t.Fatal("expected failure")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp files left after a failed build: %d", len(left))
	}
}

// layoutBase writes an OCI layout holding an image built from raw tar layers
// (what a registry base image looks like: whiteouts, opaque dirs, links).
func layoutBase(t *testing.T, layers ...[]tar.Header) string {
	t.Helper()
	img := v1.Image(empty.Image)
	for _, hs := range layers {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, h := range hs {
			h := h
			if h.Typeflag == tar.TypeReg {
				h.Size = int64(len(h.Name))
			}
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte(h.Name)) // file content = its own name
			}
		}
		tw.Close()
		data := b.Bytes()
		l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
		if err != nil {
			t.Fatal(err)
		}
		if img, err = mutate.AppendLayers(img, l); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "base")
	p, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AppendImage(img); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(dir) // the path goes into a Dockerfile: no backslashes on Windows
}

func TestCopyFromRegistryStyleBase(t *testing.T) {
	base := layoutBase(t,
		[]tar.Header{
			{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0o755},
			{Typeflag: tar.TypeReg, Name: "etc/passwd", Mode: 0o644},
			{Typeflag: tar.TypeReg, Name: "etc/old.conf", Mode: 0o644},
			{Typeflag: tar.TypeDir, Name: "usr/bin/", Mode: 0o755},
			{Typeflag: tar.TypeReg, Name: "usr/bin/busybox", Mode: 0o755},
			{Typeflag: tar.TypeLink, Name: "usr/bin/sh", Linkname: "usr/bin/busybox", Mode: 0o755},
			{Typeflag: tar.TypeSymlink, Name: "bin", Linkname: "usr/bin", Mode: 0o777},
		},
		[]tar.Header{
			{Typeflag: tar.TypeReg, Name: "etc/.wh.old.conf"},
			{Typeflag: tar.TypeReg, Name: "usr/bin/.wh.sh"},
		},
	)
	df := "FROM " + base + " AS b\nCOPY a.txt /etc/new.conf\nFROM scratch\nCOPY --from=b /etc /etc/\nCOPY --from=b /bin/busybox /busybox\n"
	code, _, errs, lay := msBuild(t, df, map[string]string{"a.txt": "A"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	if got := msNames(msLayer(t, img, 0)); got != "etc/ etc/new.conf etc/passwd" {
		t.Errorf("whiteout and added layer: %s", got)
	}
	if e := msFind(msLayer(t, img, 1), "busybox"); e == nil || e.body != "usr/bin/busybox" || e.hdr.Mode != 0o755 {
		t.Errorf("busybox via symlinked /bin: %+v", e)
	}
	// the removed hard link name is really gone
	code, _, errs, _ = msBuild(t, "FROM "+base+" AS b\nFROM scratch\nCOPY --from=b /usr/bin/sh /sh\n", nil)
	if code == 0 || !strings.Contains(errs, "not found") {
		t.Errorf("exit %d: %s", code, errs)
	}
}

// KD-008 (D-024): COPY --from keeps setuid/setgid/sticky bits of the source
// stage (the source is an image, not the build context, unlike D-023).
func TestCopyFromKeepsSpecialBitsAndNormalizeFlagDoesNotTouchThem(t *testing.T) {
	base := layoutBase(t, []tar.Header{
		{Typeflag: tar.TypeDir, Name: "bin/", Mode: 0o755},
		{Typeflag: tar.TypeReg, Name: "bin/su", Mode: 0o4755},
		{Typeflag: tar.TypeReg, Name: "bin/wall", Mode: 0o2755},
		{Typeflag: tar.TypeDir, Name: "tmp/", Mode: 0o1777},
	})
	df := "FROM " + base + " AS b\nFROM scratch\nCOPY --from=b / /r/\n"
	for _, extra := range [][]string{nil, {"--normalize-modes"}} {
		code, _, errs, lay := msBuild(t, df, nil, extra...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", extra, code, errs)
		}
		img := msImage(t, lay)
		l0 := msLayer(t, img, 0)
		if e := msFind(l0, "r/"); e == nil || e.hdr.Mode != 0o755 {
			t.Errorf("%v: the created destination directory is 0755 (D-027): %+v", extra, e)
		}
		if e := msFind(l0, "r/bin/su"); e == nil || e.hdr.Mode != 0o4755 {
			t.Errorf("%v: setuid must be kept by COPY --from: %+v", extra, e)
		}
		if e := msFind(l0, "r/bin/wall"); e == nil || e.hdr.Mode != 0o2755 {
			t.Errorf("%v: setgid must be kept: %+v", extra, e)
		}
		if e := msFind(l0, "r/tmp/"); e == nil || e.hdr.Mode != 0o1777 {
			t.Errorf("%v: sticky must be kept: %+v", extra, e)
		}
	}
}
