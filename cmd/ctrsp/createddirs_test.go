package main

import (
	"archive/tar"
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// D-036: over a registry base, --chown/--chmod on directories that COPY/ADD/
// heredoc CREATE must not be silently lost (gate run 6). Such a step inspects
// the base (targeted, once); plain steps still do not read any layer.
func TestCreatedDirectoriesKeepChownAndChmodOverRegistryBase(t *testing.T) {
	c := &fullLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	digests := alpineLike(t, b) // etc/, usr/, usr/bin/ exist; /srv and /opt do not

	last := func(df string, extra ...string) ([]msFile, string, []string) {
		t.Helper()
		c.take()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		lay := filepath.Join(t.TempDir(), "out")
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay, "--insecure"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("%q: exit %d: %s", df, code, errb.String())
		}
		img := msImage(t, lay)
		n := nLayers(t, img)
		return msLayer(t, img, n-1), errb.String(), c.take()
	}
	owner := func(es []msFile, name string, uid, gid int, mode int64) {
		t.Helper()
		e := msFind(es, name)
		if e == nil {
			t.Errorf("missing %s in %s", name, msNames(es))
			return
		}
		if e.hdr.Uid != uid || e.hdr.Gid != gid || (mode >= 0 && e.hdr.Mode != mode) {
			t.Errorf("%s: %d:%d %04o, want %d:%d %04o", name, e.hdr.Uid, e.hdr.Gid, e.hdr.Mode, uid, gid, mode)
		}
	}

	// created parents get the owner (absent in the base: /srv, /srv/conf)
	es, errs, _ := last("FROM " + b + "\nCOPY --chown=1000:1000 a.txt /srv/conf/a.txt\n")
	owner(es, "srv/", 1000, 1000, 0o755)
	owner(es, "srv/conf/", 1000, 1000, 0o755)
	owner(es, "srv/conf/a.txt", 1000, 1000, -1)
	if !strings.Contains(errs, "downloaded once for this build") {
		t.Errorf("the inspection of the registry base must be announced: %q", errs)
	}
	// --chmod on created parents: M & 0777 & ~022 (0640 stays 0640)
	es, _, _ = last("FROM " + b + "\nCOPY --chmod=0640 a.txt /srv/conf/a.txt\n")
	owner(es, "srv/", 0, 0, 0o640)
	owner(es, "srv/conf/", 0, 0, 0o640)
	owner(es, "srv/conf/a.txt", 0, 0, 0o640)
	// an existing parent (/etc) is left alone: no entry for it
	es, _, _ = last("FROM " + b + "\nCOPY --chown=1000:1000 a.txt /etc/a.txt\n")
	if msFind(es, "etc/") != nil || msFind(es, "etc/a.txt") == nil {
		t.Errorf("existing /etc must not be re-emitted: %s", msNames(es))
	}
	// heredoc and ADD go through the same path
	es, _, _ = last("FROM " + b + "\nCOPY --chown=1000:1000 <<EOF /opt/bin/x\nhi\nEOF\n")
	owner(es, "opt/", 1000, 1000, 0o755)
	owner(es, "opt/bin/", 1000, 1000, 0o755)
	es, _, _ = last("FROM " + b + "\nADD --chown=1000:1000 a.txt /opt/bin/a.txt\n")
	owner(es, "opt/bin/", 1000, 1000, 0o755)
	// COPY --from: created parents get the --chown owner too
	es, _, _ = last("FROM " + b + " AS s\nCOPY a.txt /out/a\nFROM " + b + "\nCOPY --from=s --chown=7:8 /out/a /srv/conf/a\n")
	owner(es, "srv/", 7, 8, 0o755)
	owner(es, "srv/conf/", 7, 8, 0o755)
	// --no-inspect-base: the explicit opt-out keeps the lossy behaviour (root:root parents by the runtime)
	es, errs, _ = last("FROM "+b+"\nCOPY --chown=1000:1000 a.txt /srv/conf/a.txt\n", "--no-inspect-base")
	if msFind(es, "srv/") != nil || strings.Contains(errs, "downloaded once for this build") {
		t.Errorf("--no-inspect-base must not inspect: %s %q", msNames(es), errs)
	}

	// request counts with buildImage (no push/layout reads): since D-048 every COPY with a
	// nested destination reads the base, each layer at most once; --no-inspect-base reads nothing
	count := func(df string, bo buildOpts) map[string]int {
		t.Helper()
		image.ResetScanMemo() // answers remembered from the builds above would hide the reads
		c.take()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		plan, err := dockerfile.Parse(strings.NewReader(df))
		if err != nil {
			t.Fatal(err)
		}
		img, err := buildImage(plan, ctx, nil, image.RemoteOptions{Insecure: true}, bo)
		if err != nil {
			t.Fatal(err)
		}
		image.Release(img)
		got := map[string]int{}
		for _, r := range c.take() {
			for _, d := range digests {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					got[d]++
				}
			}
		}
		return got
	}
	if got := count("FROM "+b+"\nCOPY a.txt /srv/conf/a.txt\n", buildOpts{NoInspectBase: true, Notes: &notes{quiet: true}}); len(got) != 0 {
		t.Errorf("--no-inspect-base must not read base layers: %v", got)
	}
	for _, df := range []string{
		"FROM " + b + "\nCOPY a.txt /srv/conf/a.txt\n",
		"FROM " + b + "\nCOPY --chown=1000:1000 a.txt /srv/conf/a.txt\n",
	} {
		got := count(df, buildOpts{Notes: &notes{quiet: true}})
		if len(got) == 0 {
			t.Errorf("%q: a COPY that creates directories must inspect the base", df)
		}
		for d, n := range got {
			if n > 1 {
				t.Errorf("%q: layer %s fetched %d times", df, d[:19], n)
			}
		}
	}
}

// Directories created by earlier steps of the same stage (WORKDIR, parents of an
// earlier COPY) exist: a later --chown/--chmod step must not re-emit them with
// its owner (reviewer finding on PR #48; Docker and --inspect-base agree).
func TestEarlierStepDirectoriesAreNotRechowned(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	alpineLike(t, b)
	last := func(df string, extra ...string) []msFile {
		t.Helper()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		lay := filepath.Join(t.TempDir(), "out")
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay, "--insecure", "--quiet"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("%q: exit %d: %s", df, code, errb.String())
		}
		img := msImage(t, lay)
		return msLayer(t, img, nLayers(t, img)-1)
	}
	check := func(name string, es []msFile, absent []string, present map[string][2]int) {
		t.Helper()
		for _, a := range absent {
			if msFind(es, a) != nil {
				t.Errorf("%s: %s must not be emitted (exists from an earlier step): %s", name, a, msNames(es))
			}
		}
		for n, o := range present {
			e := msFind(es, n)
			if e == nil || e.hdr.Uid != o[0] || e.hdr.Gid != o[1] {
				t.Errorf("%s: %s = %+v, want owner %v (%s)", name, n, e, o, msNames(es))
			}
		}
	}
	for _, mode := range [][]string{nil, {"--inspect-base"}} {
		tag := strings.Join(mode, " ")
		es := last("FROM "+b+"\nWORKDIR /w\nCOPY --chown=1:1 a.txt sub/a.txt\n", mode...)
		check("WORKDIR relative "+tag, es, []string{"w/"}, map[string][2]int{"w/sub/": {1, 1}, "w/sub/a.txt": {1, 1}})
		es = last("FROM "+b+"\nWORKDIR /w/x\nCOPY --chown=1:1 a.txt sub/deep/a.txt\n", mode...)
		check("WORKDIR nested "+tag, es, []string{"w/", "w/x/"}, map[string][2]int{"w/x/sub/": {1, 1}, "w/x/sub/deep/": {1, 1}})
		es = last("FROM "+b+"\nWORKDIR /w\nCOPY --chmod=0640 a.txt sub/a.txt\n", mode...)
		check("WORKDIR chmod "+tag, es, []string{"w/"}, map[string][2]int{"w/sub/": {0, 0}})
		if e := msFind(es, "w/sub/"); e == nil || e.hdr.Mode != 0o640 {
			t.Errorf("WORKDIR chmod %s: w/sub/ = %+v", tag, e)
		}
		es = last("FROM "+b+"\nCOPY a.txt /x/y/a\nCOPY --chown=1:1 a.txt /x/y/b\n", mode...)
		check("earlier COPY "+tag, es, []string{"x/", "x/y/"}, nil)
		es = last("FROM "+b+" AS s\nWORKDIR /w\nFROM s\nCOPY --chown=1:1 a.txt sub/a.txt\n", mode...)
		check("stage as base "+tag, es, []string{"w/"}, map[string][2]int{"w/sub/": {1, 1}})
	}
}

// ADD of an archive: the destination directory gets its entry in the default
// mode, with and without --chown (KD-016 closed by D-036 and D-048), exactly as
// with --inspect-base; --no-inspect-base emits no entry for it.
func TestAddArchiveChownInspectsBase(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	alpineLike(t, b)
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: "hello.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	tw.Write([]byte("hi"))
	tw.Close()
	build := func(df string, extra ...string) ([]msFile, string) {
		t.Helper()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "arc.tar"), tb.Bytes(), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		lay := filepath.Join(t.TempDir(), "out")
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay, "--insecure"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		img := msImage(t, lay)
		return msLayer(t, img, nLayers(t, img)-1), errb.String()
	}
	def, errs := build("FROM " + b + "\nADD --chown=2000:2000 arc.tar /srv/arc/\n")
	insp, _ := build("FROM "+b+"\nADD --chown=2000:2000 arc.tar /srv/arc/\n", "--inspect-base")
	if msFind(def, "srv/arc/") == nil || msNames(def) != msNames(insp) {
		t.Errorf("default mode must match --inspect-base: default=%s inspect=%s", msNames(def), msNames(insp))
	}
	if !strings.Contains(errs, "downloaded once for this build") {
		t.Errorf("the inspection of the registry base must be announced: %q", errs)
	}
	plain, _ := build("FROM " + b + "\nADD arc.tar /srv/arc/\n")
	plainInsp, _ := build("FROM "+b+"\nADD arc.tar /srv/arc/\n", "--inspect-base")
	if msFind(plain, "srv/arc/") == nil || msNames(plain) != msNames(plainInsp) {
		t.Errorf("plain ADD of an archive: default must match --inspect-base: default=%s inspect=%s", msNames(plain), msNames(plainInsp))
	}
	lossy, errs := build("FROM "+b+"\nADD arc.tar /srv/arc/\n", "--no-inspect-base")
	if msFind(lossy, "srv/arc/") != nil || strings.Contains(errs, "downloaded once for this build") {
		t.Errorf("--no-inspect-base must not inspect: %s %q", msNames(lossy), errs)
	}
}

// --no-inspect-base says what is lost for ANY step that would have triggered the
// inspection, file or directory sources alike.
func TestNoInspectBaseNoteForFileSources(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	alpineLike(t, b)
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	run1 := func(df string) string {
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		var out, errb strings.Builder
		args := []string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", filepath.Join(t.TempDir(), "o"), "--insecure", "--no-inspect-base"}
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		return errb.String()
	}
	const lost = "exact directory handling"
	if got := run1("FROM " + b + "\nCOPY --chown=1:1 a.txt /srv/x/a.txt\n"); !strings.Contains(got, lost) {
		t.Errorf("file source with --chown: %q", got)
	}
	if got := run1("FROM " + b + "\nCOPY --chmod=0640 a.txt /srv/x/a.txt\n"); !strings.Contains(got, lost) {
		t.Errorf("file source with --chmod: %q", got)
	}
	if got := run1("FROM " + b + "\nCOPY --chown=1:1 a.txt /a.txt\n"); strings.Contains(got, lost) {
		t.Errorf("root-level file destination loses nothing: %q", got)
	}
	if got := run1("FROM " + b + "\nCOPY a.txt /srv/x/a.txt\n"); strings.Contains(got, lost) {
		t.Errorf("plain COPY loses nothing: %q", got)
	}
}
