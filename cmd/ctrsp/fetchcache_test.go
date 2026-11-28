package main

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// alpineLike builds a two-layer image with real files (etc/os-release, etc/passwd)
// and pushes it to the registry.
func alpineLike(t *testing.T, ref string) []string {
	t.Helper()
	img := v1.Image(empty.Image)
	for _, hs := range [][]tar.Header{
		{{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0o755}, {Typeflag: tar.TypeReg, Name: "etc/os-release", Mode: 0o644}, {Typeflag: tar.TypeReg, Name: "etc/passwd", Mode: 0o644}, {Typeflag: tar.TypeDir, Name: "usr/", Mode: 0o755}},
		{{Typeflag: tar.TypeDir, Name: "usr/bin/", Mode: 0o755}, {Typeflag: tar.TypeReg, Name: "usr/bin/tool", Mode: 0o755}},
	} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, h := range hs {
			h := h
			if h.Typeflag == tar.TypeReg {
				h.Size = int64(len(strings.Repeat(h.Name, 2000)))
			}
			tw.WriteHeader(&h)
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte(strings.Repeat(h.Name, 2000)))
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
	r, _ := name.ParseReference(ref)
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	return layerDigests(t, img)
}

// D-034: a registry layer is fetched at most once per build, whatever mix of
// index passes, content passes (bytes copied FROM a base layer, the
// multistage-copy-from shape) and inspections (--inspect-base, repeated per
// stage) asks for it; the output image does not depend on the cache.
func TestRegistryLayersAreFetchedAtMostOncePerBuild(t *testing.T) {
	c := &fullLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	digests := alpineLike(t, b)
	df := "FROM " + b + " AS s1\nCOPY a.txt /out/a.txt\n" +
		"FROM " + b + " AS s2\nCOPY --from=s1 /out/a.txt /x\nCOPY --from=s1 /etc /etc2\nCOPY --from=s1 /usr/bin/tool /tool\n" +
		"FROM s2\nCOPY --from=s2 /etc/os-release /y\nCOPY --from=s1 /etc/passwd /z\nCOPY a.txt /w/a.txt\n"
	build := func(bo buildOpts) (string, []string) {
		t.Helper()
		c.take()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		plan, err := dockerfile.Parse(strings.NewReader(df))
		if err != nil {
			t.Fatal(err)
		}
		bo.Notes = &notes{quiet: true}
		img, err := buildImage(plan, ctx, nil, image.RemoteOptions{Insecure: true}, bo)
		if err != nil {
			t.Fatal(err)
		}
		reqs := c.take()
		d, _ := img.Digest()
		if image.FetchCacheSize() == 0 {
			t.Error("expected cached registry layers")
		}
		image.Release(img)
		if image.FetchCacheSize() != 0 {
			t.Error("Release must drop the layer cache")
		}
		return d.String(), reqs
	}
	for _, mode := range []struct {
		name string
		bo   buildOpts
	}{{"default", buildOpts{}}, {"inspect", buildOpts{InspectBase: true}}} {
		d1, reqs := build(mode.bo)
		d2, _ := build(mode.bo)
		if d1 != d2 {
			t.Errorf("%s: digest differs between identical builds: %s %s", mode.name, d1, d2)
		}
		for _, dg := range digests {
			n := 0
			for _, r := range reqs {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, dg) {
					n++
				}
			}
			if n > 1 {
				t.Errorf("%s: base layer %s fetched %d times, want at most 1", mode.name, dg[:19], n)
			}
			t.Logf("%s: base layer %s: %d GET", mode.name, dg[:19], n)
		}
	}
}

// truncatingRegistry cuts the body of GETs of the given blob after cut bytes
// (full Content-Length announced, connection aborted) and counts them.
type truncatingRegistry struct {
	h    http.Handler
	blob string
	cut  int
	mu   sync.Mutex
	gets int
}

func (c *truncatingRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, c.blob) {
		c.mu.Lock()
		c.gets++
		c.mu.Unlock()
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		w.Write(body[:c.cut])
		panic(http.ErrAbortHandler)
	}
	c.h.ServeHTTP(w, r)
}

// A registry that cuts a blob body must produce a clean error and a bounded
// number of GETs (first request + 2 restarts), not an endless re-download.
func TestTruncatingRegistryGivesCleanErrorAndBoundedGets(t *testing.T) {
	inner := registry.New()
	srv := httptest.NewServer(inner)
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(400_000, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	ls, _ := base.Layers()
	d, _ := ls[0].Digest()
	tr := &truncatingRegistry{h: inner, blob: "/blobs/" + d.String(), cut: 150_000}
	srv = httptest.NewServer(tr)
	defer srv.Close()
	host = strings.TrimPrefix(srv.URL, "http://")
	b := host + "/base:v1"
	df := "FROM " + b + " AS s\nCOPY a.txt /out/a.txt\nFROM scratch\nCOPY --from=s /out/a.txt /a\n"
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	plan, err := dockerfile.Parse(strings.NewReader(df))
	if err != nil {
		t.Fatal(err)
	}
	defer image.ReleaseFetchCache()
	_, err = buildImage(plan, ctx, nil, image.RemoteOptions{Insecure: true}, buildOpts{Notes: &notes{quiet: true}})
	if err == nil || !strings.Contains(err.Error(), d.String()) || !strings.Contains(err.Error(), "stream failed at byte") {
		t.Fatalf("want a clean error naming the layer and the offset, got %v", err)
	}
	tr.mu.Lock()
	gets := tr.gets
	tr.mu.Unlock()
	if gets != 3 {
		t.Errorf("layer GETs = %d, want 3 (first + 2 restarts)", gets)
	}
}
