package image

import (
	"archive/tar"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

type tarEntry struct {
	hdr  tar.Header
	body string
}

// lastLayer returns the entries of the top layer in tar order.
func lastLayer(t *testing.T, img v1.Image) []tarEntry {
	t.Helper()
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := layers[len(layers)-1].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var out []tarEntry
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
		out = append(out, tarEntry{*h, string(b)})
	}
}

func find(es []tarEntry, n string) *tarEntry {
	for i := range es {
		if es[i].hdr.Name == n {
			return &es[i]
		}
	}
	return nil
}

func writeFile(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func baseImage(t *testing.T) v1.Image {
	t.Helper()
	img, err := random.Image(2048, 3)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestAppendFilesContent(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "app", "run.sh"), "#!/bin/sh\n", 0o755)
	writeFile(t, filepath.Join(src, "app", "conf", "a.txt"), "hello", 0o600)
	hasLink := os.Symlink("a.txt", filepath.Join(src, "app", "conf", "link")) == nil
	if !hasLink {
		t.Log("symlinks unavailable here; symlink assertions skipped (run in Linux CI)")
	}
	other := filepath.Join(src, "single.txt")
	writeFile(t, other, "one", 0o644)

	base := baseImage(t)
	img, err := appendT(t, base, []FileSpec{
		{Src: filepath.Join(src, "app"), Dest: "/opt/app", UID: 1000, GID: 1001},
		{Src: other, Dest: "/etc/deep/dir/", Mode: 0o640, UID: 5, GID: 6},
	}, AppendOptions{Epoch: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	bl, _ := base.Layers()
	nl, _ := img.Layers()
	if len(nl) != len(bl)+1 {
		t.Fatalf("want exactly one new layer, got %d -> %d", len(bl), len(nl))
	}
	es := lastLayer(t, img)

	var prev string
	for _, e := range es { // sorted, GNU format, fixed mtime, no names
		if e.hdr.Name < prev {
			t.Errorf("entries not sorted: %q after %q", e.hdr.Name, prev)
		}
		prev = e.hdr.Name
		if e.hdr.ModTime.Unix() != 1700000000 {
			t.Errorf("%s mtime %v", e.hdr.Name, e.hdr.ModTime)
		}
		if len(e.hdr.PAXRecords) != 0 || e.hdr.Uname != "" || e.hdr.Gname != "" {
			t.Errorf("%s has extras: %+v", e.hdr.Name, e.hdr)
		}
	}
	check := func(n string, typ byte, mode int64, uid, gid int, body string) {
		t.Helper()
		e := find(es, n)
		if e == nil {
			t.Fatalf("missing %q in %v", n, names(es))
		}
		if e.hdr.Typeflag != typ || e.hdr.Mode != mode || e.hdr.Uid != uid || e.hdr.Gid != gid || e.body != body {
			t.Errorf("%s: got typ=%c mode=%o uid=%d gid=%d body=%q", n, e.hdr.Typeflag, e.hdr.Mode, e.hdr.Uid, e.hdr.Gid, e.body)
		}
	}
	// non-empty base, no InspectBase: implicit parents are not emitted (D-021)
	for _, n := range []string{"opt/", "etc/", "etc/deep/", "etc/deep/dir/"} {
		if find(es, n) != nil {
			t.Errorf("%s must not be emitted over a non-empty base", n)
		}
	}
	check("opt/app/", tar.TypeDir, 0o755, 1000, 1001, "")
	check("opt/app/conf/", tar.TypeDir, 0o755, 1000, 1001, "")
	wantMode := int64(0o600) // preserved source mode (D-021)
	if runtime.GOOS == "windows" {
		wantMode = 0o644 // source modes are synthetic on Windows hosts
	}
	check("opt/app/conf/a.txt", tar.TypeReg, wantMode, 1000, 1001, "hello")
	if hasLink {
		check("opt/app/conf/link", tar.TypeSymlink, 0o777, 1000, 1001, "")
		if l := find(es, "opt/app/conf/link").hdr.Linkname; l != "a.txt" {
			t.Errorf("linkname %q", l)
		}
	}
	check("etc/deep/dir/single.txt", tar.TypeReg, 0o640, 5, 6, "one")
	if runExec := find(es, "opt/app/run.sh"); runExec == nil || (runExec.hdr.Mode != 0o644 && runExec.hdr.Mode != 0o755) {
		t.Errorf("run.sh missing or odd mode")
	}
}

func TestModeAppliesToFilesDirModeToDirs(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "d", "f"), "x", 0o755)
	img, err := appendT(t, baseImage(t), []FileSpec{{Src: src, Dest: "/t", Mode: 0o644}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es := lastLayer(t, img)
	if e := find(es, "t/d/f"); e == nil || e.hdr.Mode != 0o644 {
		t.Errorf("file mode: %+v", e)
	}
	if e := find(es, "t/d/"); e == nil || e.hdr.Mode != 0o755 {
		t.Errorf("dir must stay 0755 when only Mode is set: %+v", e)
	}
	img, err = appendT(t, baseImage(t), []FileSpec{{Src: src, Dest: "/t", DirMode: 0o700}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es = lastLayer(t, img)
	if e := find(es, "t/d/"); e == nil || e.hdr.Mode != 0o700 {
		t.Errorf("DirMode not applied: %+v", e)
	}
	if e := find(es, "t/"); e == nil || e.hdr.Mode != 0o700 {
		t.Errorf("DirMode not applied to dest dir: %+v", e)
	}
}

// The uncompressed layer is toolchain-independent, so its diffID is pinned.
func TestGoldenDiffID(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a"), "alpha", 0o644)
	writeFile(t, filepath.Join(src, "sub", "run.sh"), "#!/bin/sh\n", 0o755)
	img, err := appendT(t, baseImage(t), []FileSpec{{Src: src, Dest: "/golden", Mode: 0o640, UID: 7, GID: 8}}, AppendOptions{Epoch: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	layers, _ := img.Layers()
	d, err := layers[len(layers)-1].DiffID()
	if err != nil {
		t.Fatal(err)
	}
	const want = "sha256:169a7a219fd8afab518607626609ba1b0e95ec8e383c78aafba8c2accd9cfcf6"
	if d.String() != want {
		t.Errorf("diffID = %s, want %s", d, want)
	}
}

func TestGzipLevelChangesBlobNotDiffID(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a"), strings.Repeat("compressible ", 5000), 0o644)
	base := baseImage(t)
	top := func(lvl int) v1.Layer {
		img, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/x"}}, AppendOptions{GzipLevel: lvl})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Release(img) })
		ls, _ := img.Layers()
		return ls[len(ls)-1]
	}
	a, b := top(0), top(9)
	da, _ := a.DiffID()
	db, _ := b.DiffID()
	ha, _ := a.Digest()
	hb, _ := b.Digest()
	if da != db || ha == hb {
		t.Errorf("diffID equal=%v digest equal=%v", da == db, ha == hb)
	}
	// Compressed() must hash to Digest() and Uncompressed() to DiffID().
	rc, _ := a.Compressed()
	defer rc.Close()
	h, _, _ := v1.SHA256(rc)
	if h != ha {
		t.Errorf("compressed hash %s != digest %s", h, ha)
	}
	ur, _ := a.Uncompressed()
	defer ur.Close()
	h2, _, _ := v1.SHA256(ur)
	if h2 != da {
		t.Errorf("uncompressed hash %s != diffID %s", h2, da)
	}
}

// appendT is AppendFiles plus Release at test end, so no cf-layer-* files leak.
func appendT(t *testing.T, base v1.Image, specs []FileSpec, opts AppendOptions) (v1.Image, error) {
	t.Helper()
	img, err := AppendFiles(base, specs, opts)
	if err == nil {
		t.Cleanup(func() { Release(img) })
	}
	return img, err
}

// TestMain points TMPDIR at a private dir and fails if any layer temp file
// survives the run (every test must Release what it builds).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cf-leakcheck-")
	if err != nil {
		panic(err)
	}
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		os.Setenv(k, dir)
	}
	code := m.Run()
	if left, _ := filepath.Glob(filepath.Join(dir, "cf-layer-*")); len(left) > 0 {
		println("LEAKED layer temp files:", len(left))
		code = 1
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

// The layer must not depend on how many goroutines read files.
func TestDigestIndependentOfGOMAXPROCS(t *testing.T) {
	src := t.TempDir()
	for i := 0; i < 300; i++ {
		writeFile(t, filepath.Join(src, fmt.Sprintf("d%d", i%7), fmt.Sprintf("f%03d", i)), strings.Repeat(fmt.Sprint(i), i*3+1), 0o644)
	}
	writeFile(t, filepath.Join(src, "big"), strings.Repeat("B", 300<<10), 0o644) // above the prefetch limit
	base := baseImage(t)
	digestAt := func(procs int) string {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
		img, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/p"}}, AppendOptions{Epoch: 5})
		if err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		return d.String()
	}
	if a, b := digestAt(1), digestAt(12); a != b {
		t.Fatalf("GOMAXPROCS=1 digest %s != GOMAXPROCS=12 digest %s", a, b)
	}
}

func names(es []tarEntry) []string {
	var n []string
	for _, e := range es {
		n = append(n, e.hdr.Name)
	}
	return n
}

func TestReproducible(t *testing.T) {
	src := t.TempDir()
	for _, f := range []string{"z", "a", "m/n", "m/b"} {
		writeFile(t, filepath.Join(src, f), "content "+f, 0o644)
	}
	base := baseImage(t)
	build := func() string {
		img, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/data", UID: 1, GID: 1}}, AppendOptions{Epoch: 42})
		if err != nil {
			t.Fatal(err)
		}
		img, err = Mutate(img, ConfigChange{Env: []string{"A=1"}, Labels: map[string]string{"k": "v"}, Cmd: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		d, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return d.String()
	}
	a, b := build(), build()
	if a != b {
		t.Fatalf("not reproducible: %s != %s", a, b)
	}
	// different epoch must change the digest
	img, _ := appendT(t, base, []FileSpec{{Src: src, Dest: "/data", UID: 1, GID: 1}}, AppendOptions{Epoch: 43})
	if d, _ := img.Digest(); d.String() == a {
		t.Fatal("epoch ignored")
	}
}

func TestRejectsTraversal(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "x", 0o644)
	for _, d := range []string{"../etc/passwd", "/a/../../b", "a/..", "..\\x", ""} {
		if _, err := appendT(t, baseImage(t), []FileSpec{{Src: filepath.Join(src, "f"), Dest: d}}, AppendOptions{}); err == nil {
			t.Errorf("dest %q accepted", d)
		}
	}
	// writing below a symlink created in the same layer must be rejected
	l := t.TempDir()
	if err := os.Symlink("/etc", filepath.Join(l, "evil")); err != nil {
		t.Skip("symlinks unavailable")
	}
	_, err := appendT(t, baseImage(t), []FileSpec{
		{Src: filepath.Join(l, "evil"), Dest: "/x/evil"},
		{Src: filepath.Join(src, "f"), Dest: "/x/evil/passwd"},
	}, AppendOptions{})
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("symlink escape not rejected: %v", err)
	}
}

func TestMutate(t *testing.T) {
	base := baseImage(t)
	img, err := Mutate(base, ConfigChange{
		Env: []string{"A=1", "B=2"}, Labels: map[string]string{"l": "1"}, User: "10:10", Workdir: "/w",
		Entrypoint: []string{"/e"}, Cmd: []string{"c"}, ExposedPorts: []string{"80", "53/udp"},
		Volumes: []string{"/v"}, StopSignal: "SIGINT", Shell: []string{"/bin/sh", "-c"},
		Healthcheck: &v1.HealthConfig{Test: []string{"CMD", "true"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err = Mutate(img, ConfigChange{Env: []string{"A=9"}, ClearCmd: true})
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	c := cf.Config
	if strings.Join(c.Env, ",") != "A=9,B=2" || c.Labels["l"] != "1" || c.User != "10:10" || c.WorkingDir != "/w" ||
		c.Entrypoint[0] != "/e" || len(c.Cmd) != 0 || len(c.ExposedPorts) != 2 || c.ExposedPorts["80/tcp"] != struct{}{} ||
		len(c.Volumes) != 1 || c.StopSignal != "SIGINT" || len(c.Shell) != 2 || c.Healthcheck.Test[1] != "true" {
		t.Errorf("unexpected config: %+v", c)
	}
	if _, err := Mutate(base, ConfigChange{Env: []string{"bad"}}); err == nil {
		t.Error("bad env accepted")
	}
}

type counter struct {
	mu   sync.Mutex
	reqs []string // "METHOD path?query"
	h    http.Handler
}

func (c *counter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r.Method+" "+r.URL.RequestURI())
	c.mu.Unlock()
	c.h.ServeHTTP(w, r)
}

func (c *counter) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reqs
	c.reqs = nil
	return r
}

func TestRemoteToRemoteDoesNotTouchBaseLayers(t *testing.T) {
	c := &counter{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	base, err := random.Image(100_000, 3)
	if err != nil {
		t.Fatal(err)
	}
	baseRef, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(baseRef, base); err != nil {
		t.Fatal(err)
	}
	c.take()

	src := t.TempDir()
	writeFile(t, filepath.Join(src, "hello.txt"), "hi", 0o644)

	opened, err := Open(host+"/base:v1", RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	img, err := appendT(t, opened, []FileSpec{{Src: src, Dest: "/srv"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	img, err = Mutate(img, ConfigChange{Env: []string{"X=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := Push(img, host+"/out:v1", RemoteOptions{}); err != nil {
		t.Fatal(err)
	}
	reqs := c.take()

	baseLayers, _ := base.Layers()
	for _, l := range baseLayers {
		d, _ := l.Digest()
		for _, r := range reqs {
			isBlob := strings.Contains(r, "/blobs/")
			if isBlob && strings.Contains(r, d.String()) && !strings.HasPrefix(r, "HEAD ") && !strings.HasPrefix(r, "POST ") {
				t.Errorf("base layer %s touched: %s", d, r)
			}
		}
	}
	for _, r := range reqs {
		if strings.HasPrefix(r, "GET ") && strings.Contains(r, "/blobs/sha256:") {
			cfgDigest, _ := base.ConfigName()
			if !strings.Contains(r, cfgDigest.String()) {
				t.Errorf("unexpected blob download: %s", r)
			}
		}
	}

	puts := 0
	for _, r := range reqs {
		if strings.HasPrefix(r, "PUT ") && strings.Contains(r, "/blobs/uploads/") {
			puts++
		}
	}
	if puts != 2 { // new layer + new config only
		t.Errorf("blob uploads = %d, want 2 (new layer + config)", puts)
	}

	// the result is complete and readable from the registry
	outRef, _ := name.ParseReference(host + "/out:v1")
	got, err := remote.Image(outRef)
	if err != nil {
		t.Fatal(err)
	}
	gl, _ := got.Layers()
	if len(gl) != len(baseLayers)+1 {
		t.Fatalf("layers %d", len(gl))
	}
	oci, err := ToOCI(img) // Push stores OCI media types, like WriteLayout (D-026)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := oci.Digest()
	if d, _ := got.Digest(); d != want {
		t.Errorf("digest mismatch %s != %s", d, want)
	}
	t.Logf("%d registry requests for remote->remote append:\n%s", len(reqs), strings.Join(reqs, "\n"))
}

func TestLayoutRoundTripAndScratch(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "data", 0o644)
	base, err := Open("scratch", RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	img, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "layout")
	if err := WriteLayout(img, dir); err != nil {
		t.Fatal(err)
	}
	back, err := Open(dir, RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	oci, err := ToOCI(img)
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := oci.Digest()
	d2, _ := back.Digest()
	if d1 != d2 {
		t.Fatalf("%s != %s", d1, d2)
	}
	if e := find(lastLayer(t, back), "f"); e == nil || e.body != "data" {
		t.Error("file missing after layout round trip")
	}
	// layout as a base for a further layer
	img2, err := appendT(t, back, []FileSpec{{Src: src, Dest: "/again"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if l, _ := img2.Layers(); len(l) != 2 {
		t.Errorf("layers %d", len(l))
	}
}
