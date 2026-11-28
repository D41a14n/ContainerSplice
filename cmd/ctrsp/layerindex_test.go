package main

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"containersplice.org/containersplice/internal/image"
)

// The tests of this package must never read or write the developer's real
// base-layer index: every test process gets its own cache directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ctrsp-test-cache-")
	if err != nil {
		panic(err)
	}
	os.Setenv("CTRSP_CACHE_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type tarEnt struct {
	name string
	typ  byte
	body string
}

func tarLayer(t *testing.T, ents []tarEnt) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body))}
		if e.typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if e.typ == tar.TypeSymlink {
			h.Linkname = e.body
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// indexFixture pushes a two-layer base whose upper layer carries a whiteout, an
// opaque directory and a path that changes its type, and returns a Dockerfile
// whose steps depend on each of them.
func indexFixture(t *testing.T) (c *reqLog, host, ctx string, layerDigests []string, done func()) {
	t.Helper()
	c = &reqLog{h: registry.New()}
	srv := httptest.NewServer(c)
	host = strings.TrimPrefix(srv.URL, "http://")
	lower := tarLayer(t, []tarEnt{
		{"opt/", tar.TypeDir, ""}, {"opt/a/", tar.TypeDir, ""}, {"opt/a/f", tar.TypeReg, "x"},
		{"srv/", tar.TypeDir, ""}, {"srv/x/", tar.TypeDir, ""}, {"srv/x/old/", tar.TypeDir, ""},
		{"etc/", tar.TypeDir, ""}, {"etc/keep", tar.TypeReg, "k"},
		{"data/", tar.TypeDir, ""}, {"data/link", tar.TypeSymlink, "/etc"},
	})
	upper := tarLayer(t, []tarEnt{
		{"opt/.wh.a", tar.TypeReg, ""},              // opt/a is gone
		{"srv/x/", tar.TypeDir, ""},                 // srv/x stays, its old content is hidden
		{"srv/x/.wh..wh..opq", tar.TypeReg, ""},     //
		{"var/", tar.TypeDir, ""},                   //
		{"var/d/", tar.TypeDir, ""},                 // only in the upper layer
		{"./usr/", tar.TypeDir, ""},                 // uncleaned name
		{"usr/share/", tar.TypeDir, ""},             //
		{"usr/share/\xffodd", tar.TypeReg, "bytes"}, // not UTF-8
	})
	base, err := mutate.AppendLayers(empty.Image, lower, upper)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	for _, l := range []v1.Layer{lower, upper} {
		d, _ := l.Digest()
		layerDigests = append(layerDigests, d.String())
	}
	ctx = t.TempDir()
	os.WriteFile(filepath.Join(ctx, "f"), []byte("F"), 0o644)
	df := "FROM " + host + "/base:v1\n" +
		"WORKDIR /opt/a/b\n" + // opt exists, a was whited out: a and b are created
		"COPY f /srv/x/old/new/f\n" + // srv/x exists, old is hidden by the opaque marker
		"COPY f /var/d/sub/f\n" + // var/d exists in the upper layer only
		"COPY f /etc/keep2\n" + // etc exists in the lower layer only
		"COPY f /usr/share/doc/f\n" +
		"COPY f /brand/new/f\n" // absent everywhere: every layer has to be known
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	return c, host, ctx, layerDigests, srv.Close
}

// D-052: only the first build on a machine downloads a registry base for
// inspection. Later builds (new processes) read the layer index, download no
// base layer and produce the same image; --no-base-index reads the layers again
// and still produces the same image.
func TestBaseLayerIndexSkipsDownloadAfterFirstBuild(t *testing.T) {
	c, host, ctx, layerDigests, done := indexFixture(t)
	defer done()
	build := func(tag string, extra ...string) (digest string, layerGETs int) {
		t.Helper()
		image.ForgetScans() // what a new process knows: nothing in memory, the index files stay
		c.take()
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:" + tag, "--insecure", "--quiet"}, extra...)
		var out, errb strings.Builder
		if code := run(args, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", tag, code, errb.String())
		}
		for _, r := range c.take() {
			for _, d := range layerDigests {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					layerGETs++
				}
			}
		}
		return strings.TrimSpace(out.String()), layerGETs
	}
	image.ResetScanMemo() // no index files from other tests
	cold, coldGETs := build("cold")
	if coldGETs != 2 {
		t.Fatalf("first build must download each of the 2 base layers once, got %d layer GETs", coldGETs)
	}
	if _, reads := image.LayerIndexStats(); reads != 2 { // later steps of the same build reuse the listing from memory
		t.Errorf("first build: %d layers read, want 2", reads)
	}
	warm, warmGETs := build("warm")
	if warmGETs != 0 {
		t.Errorf("second build must download no base layer, got %d layer GETs", warmGETs)
	}
	if hits, reads := image.LayerIndexStats(); hits == 0 || reads != 0 {
		t.Errorf("second build: hits=%d reads=%d, want hits and no read", hits, reads)
	}
	off, offGETs := build("off", "--no-base-index")
	if offGETs != 2 {
		t.Errorf("--no-base-index must read the layers again, got %d layer GETs", offGETs)
	}
	if cold != warm || cold != off {
		t.Errorf("the index must not change the image: cold %s, warm %s, off %s", cold, warm, off)
	}
	if !strings.HasPrefix(cold, "sha256:") {
		t.Fatalf("no digest printed: %q", cold)
	}
	// A destination below a base symlink is refused with a warm index exactly as without one.
	os.WriteFile(filepath.Join(ctx, "Dockerfile.link"), []byte("FROM "+host+"/base:v1\nCOPY f /data/link/f\n"), 0o644)
	for _, extra := range [][]string{nil, {"--no-base-index"}} {
		image.ForgetScans()
		c.take()
		var out, errb strings.Builder
		args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile.link"), "-C", ctx, "--push=" + host + "/out:link", "--insecure", "--quiet"}, extra...)
		if code := run(args, &out, &errb); code == 0 || !strings.Contains(errb.String(), "file or symlink in the base image") {
			t.Errorf("%v: a destination below a base symlink must be refused, got exit %d: %s", extra, code, errb.String())
		}
		gets := 0
		for _, r := range c.take() {
			for _, d := range layerDigests {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					gets++
				}
			}
		}
		if (extra == nil) != (gets == 0) {
			t.Errorf("%v: %d layer GETs (warm index: none; index off: some)", extra, gets)
		}
	}
	// The directory entries the index decides are really in the image.
	img, err := remote.Image(mustRef(t, host+"/out:warm"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]byte{}
	ls, _ := img.Layers()
	for _, l := range ls[2:] {
		rc, _ := l.Uncompressed()
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			got[strings.TrimSuffix(h.Name, "/")] = h.Typeflag
		}
		rc.Close()
	}
	for _, p := range []string{"opt/a", "opt/a/b", "srv/x/old", "srv/x/old/new", "var/d/sub", "usr/share/doc", "brand", "brand/new"} {
		if got[p] != tar.TypeDir {
			t.Errorf("directory entry %q missing in the new layers (have %v)", p, got)
		}
	}
	for _, p := range []string{"opt", "srv", "srv/x", "var", "var/d", "etc", "usr", "usr/share"} {
		if _, ok := got[p]; ok {
			t.Errorf("existing base directory %q must not get an entry", p)
		}
	}
}

func mustRef(t *testing.T, s string) name.Reference {
	t.Helper()
	r, err := name.ParseReference(s, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A damaged, truncated or foreign index file is ignored: the layer is read
// again, the file is replaced, and the image is the same.
func TestBaseLayerIndexIgnoresDamagedFiles(t *testing.T) {
	c, host, ctx, layerDigests, done := indexFixture(t)
	defer done()
	build := func(tag string) (string, int) {
		t.Helper()
		image.ForgetScans()
		c.take()
		var out, errb strings.Builder
		if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:" + tag, "--insecure", "--quiet"}, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", tag, code, errb.String())
		}
		n := 0
		for _, r := range c.take() {
			for _, d := range layerDigests {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					n++
				}
			}
		}
		return strings.TrimSpace(out.String()), n
	}
	image.ResetScanMemo()
	want, _ := build("first")
	dir := filepath.Join(os.Getenv("CTRSP_CACHE_DIR"), "layer-index", "v1", "sha256")
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(files) != 2 {
		t.Fatalf("want 2 index files in %s, got %v", dir, files)
	}
	good := map[string][]byte{}
	for _, f := range files {
		good[f], _ = os.ReadFile(f)
		if st, _ := os.Stat(f); st.Size() > 4096 {
			t.Errorf("index file %s is %d bytes for a tiny layer", f, st.Size())
		}
	}
	damage := map[string]func(b []byte) []byte{
		"truncated":   func(b []byte) []byte { return b[:len(b)/2] },
		"garbage":     func(b []byte) []byte { return []byte("not an index") },
		"empty":       func(b []byte) []byte { return nil },
		"bit flipped": func(b []byte) []byte { c := append([]byte(nil), b...); c[len(c)/2] ^= 0x40; return c },
	}
	for kind, f := range damage {
		for p, b := range good {
			os.WriteFile(p, f(b), 0o600)
		}
		got, gets := build("damaged")
		if got != want {
			t.Errorf("%s index: image changed: %s, want %s", kind, got, want)
		}
		if gets != 2 {
			t.Errorf("%s index: the 2 layers must be read again, got %d layer GETs", kind, gets)
		}
		for p, b := range good {
			if now, _ := os.ReadFile(p); !bytes.Equal(now, b) {
				t.Errorf("%s index: file %s was not rewritten to the same content", kind, filepath.Base(p))
			}
		}
	}
	// The index of one layer under the name of the other must not be used.
	os.WriteFile(files[0], good[files[1]], 0o600)
	os.WriteFile(files[1], good[files[0]], 0o600)
	if got, gets := build("swapped"); got != want || gets != 2 {
		t.Errorf("swapped index files: digest %s (want %s), %d layer GETs (want 2)", got, want, gets)
	}
}
