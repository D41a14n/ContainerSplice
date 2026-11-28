package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"containersplice.org/containersplice/internal/image"
)

type reqLog struct {
	h    http.Handler
	mu   sync.Mutex
	reqs []string
}

func (c *reqLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	c.h.ServeHTTP(w, r)
}

func (c *reqLog) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reqs
	c.reqs = nil
	return r
}

// D-048: the default output must be Docker-identical, so a registry base IS
// inspected by default (the layers the answer needs are downloaded, each at
// most once); --no-inspect-base is the opt-out that downloads nothing and gives
// up the directory entries; --inspect-base is the explicit spelling of the default.
func TestRegistryBaseInspectionPolicy(t *testing.T) {
	c := &reqLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	base, err := random.Image(50_000, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	var layerDigests []string
	ls, _ := base.Layers()
	for _, l := range ls {
		d, _ := l.Digest()
		layerDigests = append(layerDigests, d.String())
	}
	c.take()

	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+host+"/base:v1\nWORKDIR /srv/app\nCOPY a.txt /opt/new/a.txt\n"), 0o644)

	build := func(tag string, extra ...string) (stderr string, layers int, layerGETs int) {
		t.Helper()
		image.ResetScanMemo() // answers remembered from an earlier build would hide the reads
		c.take()
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:" + tag, "--insecure"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", extra, code, errb.String())
		}
		for _, r := range c.take() {
			if strings.HasPrefix(r, "GET ") {
				for _, d := range layerDigests {
					if strings.Contains(r, d) {
						layerGETs++
					}
				}
			}
		}
		oref, _ := name.ParseReference(host + "/out:" + tag)
		img, err := remote.Image(oref)
		if err != nil {
			t.Fatal(err)
		}
		ol, _ := img.Layers()
		return errb.String(), len(ol), layerGETs
	}

	digestOf := func(tag string) string {
		t.Helper()
		oref, _ := name.ParseReference(host + "/out:" + tag)
		img, err := remote.Image(oref)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		return d.String()
	}
	const downloadNote, optOutNote = "downloaded once for this build", "not inspected"

	// default: the base is read (each layer at most once), WORKDIR gets its layer, one informational line
	stderr, n, gets := build("default")
	if gets == 0 || gets > len(layerDigests) {
		t.Errorf("the default must read the base, each layer at most once: %d layer GETs for %d layers", gets, len(layerDigests))
	}
	if n != 4 {
		t.Errorf("default: want base(2) + WORKDIR + COPY, got %d layers", n)
	}
	if strings.Count(stderr, downloadNote) != 1 || !strings.Contains(stderr, "--no-inspect-base") || strings.Contains(stderr, optOutNote) {
		t.Errorf("one note about the download expected, got %q", stderr)
	}
	if stderr, _, _ = build("quiet", "--quiet"); stderr != "" {
		t.Errorf("--quiet: %q", stderr)
	}
	// --inspect-base is the same build, without the note (the download was asked for)
	stderr, n, gets = build("inspect", "--inspect-base")
	if gets == 0 || n != 4 || stderr != "" {
		t.Errorf("--inspect-base: gets=%d layers=%d stderr=%q", gets, n, stderr)
	}
	if a, b := digestOf("default"), digestOf("inspect"); a != b {
		t.Errorf("the default and --inspect-base must give the same image: %s != %s", a, b)
	}
	// explicit opt-out: no download, no directory-only layers, one note saying what is given up
	stderr, n, gets = build("no", "--no-inspect-base")
	if gets != 0 || n != 3 {
		t.Errorf("--no-inspect-base: gets=%d layers=%d", gets, n)
	}
	if strings.Count(stderr, optOutNote) != 1 || strings.Contains(stderr, downloadNote) {
		t.Errorf("--no-inspect-base: one opt-out note expected, got %q", stderr)
	}
	if stderr, n, gets = build("noq", "--no-inspect-base", "--quiet"); gets != 0 || n != 3 || stderr != "" {
		t.Errorf("--no-inspect-base --quiet: gets=%d layers=%d stderr=%q", gets, n, stderr)
	}

	var out, errb strings.Builder
	if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", filepath.Join(t.TempDir(), "o"), "--inspect-base", "--no-inspect-base"}, &out, &errb); code == 0 {
		t.Error("contradicting flags must fail")
	}
}

func TestIsRegistryRef(t *testing.T) {
	dir := inspectBase(t)
	for ref, want := range map[string]bool{"scratch": false, "": false, dir: false, "alpine:3.20": true, "localhost:5000/x@sha256:" + strings.Repeat("a", 64): true} {
		if got := image.IsRegistryRef(ref); got != want {
			t.Errorf("IsRegistryRef(%q) = %v", ref, got)
		}
	}
}

// A stage built FROM a stage that rests on a registry base inherits "remote":
// by default it is inspected like its parent, each base layer at most once per
// build (D-034, D-048); --no-inspect-base downloads nothing for either stage.
func TestStageOverRegistryBaseInheritsInspection(t *testing.T) {
	c := &reqLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(50_000, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	var digests []string
	ls, _ := base.Layers()
	for _, l := range ls {
		d, _ := l.Digest()
		digests = append(digests, d.String())
	}
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+host+"/base:v1 AS s1\nWORKDIR /a/b\nFROM s1\nWORKDIR /c/d\nCOPY a.txt /opt/new/a.txt\n"), 0o644)
	build := func(tag string, extra ...string) (stderr string, layers int, gets map[string]int) {
		t.Helper()
		image.ResetScanMemo() // answers remembered from an earlier build would hide the reads
		c.take()
		var out, errb strings.Builder
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:" + tag, "--insecure"}, extra...)
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", extra, code, errb.String())
		}
		gets = map[string]int{}
		for _, r := range c.take() {
			for _, d := range digests {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					gets[d]++
				}
			}
		}
		oref, _ := name.ParseReference(host + "/out:" + tag)
		img, err := remote.Image(oref)
		if err != nil {
			t.Fatal(err)
		}
		ol, _ := img.Layers()
		return errb.String(), len(ol), gets
	}

	stderr, n, gets := build("v1")
	if len(gets) == 0 {
		t.Error("the default must inspect the registry base of both stages")
	}
	for d, k := range gets {
		if k > 1 {
			t.Errorf("base layer %s downloaded %d times in one build", d[:19], k)
		}
	}
	if strings.Count(stderr, "downloaded once for this build") != 1 || strings.Contains(stderr, "not inspected") {
		t.Errorf("one note about the download expected: %q", stderr)
	}
	if n != 5 {
		t.Errorf("want base(2) + WORKDIR /a/b + WORKDIR /c/d + COPY, got %d layers", n)
	}

	stderr, n, gets = build("v2", "--no-inspect-base")
	if len(gets) != 0 {
		t.Errorf("--no-inspect-base downloaded base layers: %v", gets)
	}
	if strings.Count(stderr, "not inspected") != 1 {
		t.Errorf("one opt-out note expected: %q", stderr)
	}
	if n != 3 {
		t.Errorf("--no-inspect-base: want base(2) + COPY only, got %d layers", n)
	}
}

// Notes over a registry base: the default says once that the base is downloaded
// for inspection (D-048); --no-inspect-base keeps the D-027 limitation note for
// --chown/--chmod on created directories; --inspect-base and --quiet say nothing.
func TestChownDirectoryNoteOverRegistryBase(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(10_000, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	ctx := t.TempDir()
	os.MkdirAll(filepath.Join(ctx, "d"), 0o755)
	os.WriteFile(filepath.Join(ctx, "d", "f"), []byte("f"), 0o644)
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	build := func(df string, extra ...string) string {
		t.Helper()
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", filepath.Join(t.TempDir(), "o"), "--insecure"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		return errb.String()
	}
	const dflt = "downloaded once for this build" // D-048: default inspection of a registry base
	const lossy = "exact directory handling"      // --no-inspect-base: the D-027 limitation note
	df := "FROM " + host + "/base:v1\nCOPY --chown=1:1 d /opt/d\n"
	if got := build(df); strings.Count(got, dflt) != 1 || strings.Contains(got, lossy) {
		t.Errorf("want the default-inspection note once, got %q", got)
	}
	if got := build(df, "--quiet"); got != "" {
		t.Errorf("--quiet: %q", got)
	}
	if got := build(df, "--inspect-base"); got != "" {
		t.Errorf("no note when inspection is asked for: %q", got)
	}
	if got := build(df, "--no-inspect-base"); !strings.Contains(got, lossy) || strings.Contains(got, dflt) {
		t.Errorf("--no-inspect-base keeps the limitation note: %q", got)
	}
	// file sources with a nested destination are inspected too, with or without --chown
	if got := build("FROM " + host + "/base:v1\nCOPY --chown=1:1 a.txt /opt/a.txt\n"); strings.Count(got, dflt) != 1 {
		t.Errorf("file source with nested destination: %q", got)
	}
	if got := build("FROM " + host + "/base:v1\nCOPY a.txt /opt/a.txt\n"); strings.Count(got, dflt) != 1 || strings.Contains(got, lossy) {
		t.Errorf("plain COPY with a nested destination: %q", got)
	}
	// a destination directly under / creates no parent, but it is still checked against
	// the base (a directory or symlink there changes the result): same note; the opt-out
	// has nothing to say about it
	if got := build("FROM " + host + "/base:v1\nCOPY --chown=1:1 a.txt /a.txt\n"); strings.Count(got, dflt) != 1 {
		t.Errorf("root-level destination: %q", got)
	}
	if got := build("FROM "+host+"/base:v1\nCOPY --chown=1:1 a.txt /a.txt\n", "--no-inspect-base"); got != "" {
		t.Errorf("root-level destination with --no-inspect-base: %q", got)
	}
}

// D-048: inspection only reads the base when a step needs it. A metadata-only
// build over a registry base issues no layer GET and prints no note.
func TestMetadataOnlyBuildReadsNoBaseLayer(t *testing.T) {
	c := &reqLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(50_000, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	var digests []string
	ls, _ := base.Layers()
	for _, l := range ls {
		d, _ := l.Digest()
		digests = append(digests, d.String())
	}
	image.ResetScanMemo()
	c.take()
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+host+"/base:v1\nENV A=1\nLABEL b=2\nUSER 1000\nEXPOSE 80\nCMD [\"/x\"]\n"), 0o644)
	var out, errb strings.Builder
	if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:meta", "--insecure"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	reqs := c.take()
	if len(reqs) == 0 {
		t.Fatal("no registry request was logged: the check below would pass vacuously")
	}
	for _, r := range reqs {
		for _, d := range digests {
			if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
				t.Errorf("metadata-only build downloaded a base layer: %s", r)
			}
		}
	}
	if errb.String() != "" {
		t.Errorf("metadata-only build must print no note: %q", errb.String())
	}
}
