package main

import (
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
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// fullLog records method, path and query of every registry request.
type fullLog struct {
	h    http.Handler
	mu   sync.Mutex
	reqs []string
}

func (c *fullLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r.Method+" "+r.URL.RequestURI())
	c.mu.Unlock()
	c.h.ServeHTTP(w, r)
}

func (c *fullLog) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reqs
	c.reqs = nil
	return r
}

// Gate run 5 saw ~3.7 MB of loopback traffic for multi-stage builds over a
// registry base. Analysis (D-032): not a lost mount. The base layers of the
// FINAL image keep their remote identity (*remote.MountableLayer, mounted by the
// push, never uploaded); the bytes are DOWNLOADS: `COPY --from=<stage>` builds
// the stage's merged view, which must read every layer of that stage once (the
// source path or one of its ancestors may live in, or be hidden by, a base
// layer). Since D-048 every COPY destination is also checked against the base
// (inspection), which reads the base layers too; the fetch cache (D-034) makes
// that one download per layer and build, shared with the view. Only
// --no-inspect-base without COPY --from downloads nothing.
func TestMultiStageKeepsMountableBaseLayersAndReadsViewLayersOnce(t *testing.T) {
	c := &fullLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(200_000, 3)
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
	b := host + "/base:v1"
	for _, tc := range []struct {
		name, df string
		reads    int // how many times each base layer is downloaded
		noInsp   bool
	}{
		{"single stage", "FROM " + b + "\nCOPY a.txt /opt/a.txt\n", 1, false},
		{"single stage, no inspection", "FROM " + b + "\nCOPY a.txt /opt/a.txt\n", 0, true},
		{"copy from", "FROM " + b + " AS s\nCOPY a.txt /out/a.txt\nFROM " + b + "\nCOPY --from=s /out/a.txt /opt/a.txt\n", 1, false},
		{"stage as base", "FROM " + b + " AS s\nENV X=1\nCOPY a.txt /a.txt\nFROM s\nCOPY a.txt /b.txt\nCOPY --from=s /a.txt /c.txt\n", 1, false},
		{"stage as base without copy from", "FROM " + b + " AS s\nCOPY a.txt /a.txt\nFROM s\nCOPY a.txt /b.txt\n", 1, false},
		{"stage as base without copy from, no inspection", "FROM " + b + " AS s\nCOPY a.txt /a.txt\nFROM s\nCOPY a.txt /b.txt\n", 0, true},
	} {
		image.ResetScanMemo() // answers remembered from the case before would hide the reads
		c.take()
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(tc.df), 0o644)
		plan, err := dockerfile.Parse(strings.NewReader(tc.df))
		if err != nil {
			t.Fatal(err)
		}
		img, err := buildImage(plan, ctx, nil, image.RemoteOptions{Insecure: true}, buildOpts{NoInspectBase: tc.noInsp, Notes: &notes{quiet: true}})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		oci, err := image.ToOCI(img)
		if err != nil {
			t.Fatal(err)
		}
		// identity: the base layers of the final image are still mountable layers of the base repository
		fl, _ := oci.Layers()
		for i := range digests {
			ml, ok := fl[i].(*remote.MountableLayer)
			if !ok {
				t.Fatalf("%s: base layer %d lost its remote identity: %T", tc.name, i, fl[i])
			}
			if got := ml.Reference.Context().RepositoryStr(); got != "base" {
				t.Errorf("%s: base layer %d mounts from %q", tc.name, i, got)
			}
		}
		for i := len(digests); i < len(fl); i++ {
			if _, ok := fl[i].(*remote.MountableLayer); ok {
				t.Errorf("%s: new layer %d claims to be a remote layer", tc.name, i)
			}
		}
		image.Release(img)
		// traffic while building: every base layer is downloaded exactly `reads` times
		reqs := c.take()
		for _, d := range digests {
			n := 0
			for _, r := range reqs {
				if strings.HasPrefix(r, "GET ") && strings.Contains(r, d) {
					n++
				}
			}
			if n != tc.reads {
				t.Errorf("%s: base layer %s downloaded %d times, want %d", tc.name, d[:19], n, tc.reads)
			}
		}
	}
}

// repoRegistry makes the in-process registry behave like a real one with
// per-repository blob visibility: HEAD /v2/<repo>/blobs/<digest> is 404 unless
// the blob was uploaded to, or mounted into, THAT repository; a cross-repository
// mount succeeds only if the source repository has the blob. (registry.New()
// keeps one global blob store, which hides lost mounts.)
type repoRegistry struct {
	h     http.Handler
	mu    sync.Mutex
	blobs map[string]map[string]bool // repo -> digest set
	reqs  []string
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func (r *repoRegistry) has(repo, d string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.blobs[repo][d]
}

func (r *repoRegistry) add(repo, d string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.blobs[repo] == nil {
		r.blobs[repo] = map[string]bool{}
	}
	r.blobs[repo][d] = true
}

func (r *repoRegistry) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := r.reqs
	r.reqs = nil
	return x
}

func (r *repoRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req.Method+" "+req.URL.RequestURI())
	r.mu.Unlock()
	p := strings.TrimPrefix(req.URL.Path, "/v2/")
	if i := strings.Index(p, "/blobs/"); i > 0 {
		repo, rest := p[:i], p[i+len("/blobs/"):]
		switch {
		case req.Method == http.MethodHead && strings.HasPrefix(rest, "sha256:"):
			if !r.has(repo, rest) {
				http.NotFound(w, req)
				return
			}
		case req.Method == http.MethodPost && strings.HasPrefix(rest, "uploads"):
			if d, from := req.URL.Query().Get("mount"), req.URL.Query().Get("from"); d != "" {
				if r.has(from, d) {
					r.add(repo, d)
					w.Header().Set("Location", "/v2/"+repo+"/blobs/"+d)
					w.WriteHeader(http.StatusCreated)
					return
				}
				req.URL.RawQuery = "" // mount refused: the client falls back to an upload
			}
		case req.Method == http.MethodPut && strings.HasPrefix(rest, "uploads"):
			sw := &statusWriter{ResponseWriter: w, code: 200}
			r.h.ServeHTTP(sw, req)
			if d := req.URL.Query().Get("digest"); d != "" && sw.code < 300 {
				r.add(repo, d)
			}
			return
		}
	}
	r.h.ServeHTTP(w, req)
}

func layerDigests(t *testing.T, img interface {
	Layers() ([]v1.Layer, error)
}) []string {
	t.Helper()
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range ls {
		d, _ := l.Digest()
		out = append(out, d.String())
	}
	return out
}

// With per-repository blob visibility, a lost mount shows as an upload. Two base
// repositories (A and B) check that every base layer is mounted from ITS OWN
// repository, also when a stage over A is used by a final stage over B.
func TestMultiStagePushMountsEachBaseFromItsOwnRepository(t *testing.T) {
	rr := &repoRegistry{h: registry.New(), blobs: map[string]map[string]bool{}}
	srv := httptest.NewServer(rr)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	imgs := map[string]v1.Image{}
	digs := map[string][]string{}
	for _, repo := range []string{"a", "b"} {
		img, err := random.Image(150_000, 2)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := name.ParseReference(host + "/" + repo + ":v1")
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		imgs[repo] = img
		digs[repo] = layerDigests(t, img)
	}
	A, B := host+"/a:v1", host+"/b:v1"
	n := 0
	for _, tc := range []struct {
		name, df string
		from     string // repository the final image's base layers must come from
	}{
		{"single stage over A", "FROM " + A + "\nCOPY a.txt /x\n", "a"},
		{"copy from A into B", "FROM " + A + " AS s\nCOPY a.txt /out/a.txt\nFROM " + B + "\nCOPY --from=s /out/a.txt /x\n", "b"},
		{"copy from B into A", "FROM " + B + " AS s\nCOPY a.txt /out/a.txt\nFROM " + A + "\nCOPY --from=s /out/a.txt /x\n", "a"},
		{"stage as base over B", "FROM " + A + " AS s\nCOPY a.txt /a\nFROM " + B + " AS t\nCOPY --from=s /a /b\nFROM t\nCOPY a.txt /c\n", "b"},
	} {
		n++
		outRepo := "out" + strconv.Itoa(n) // a fresh repository per case: earlier pushes must not hide a lost mount
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(tc.df), 0o644)
		rr.take()
		tag := strings.ReplaceAll(tc.name, " ", "")
		var out, errb strings.Builder
		if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/" + outRepo + ":" + tag, "--insecure", "--quiet"}, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", tc.name, code, errb.String())
		}
		reqs := rr.take()
		wantBase := digs[tc.from]
		other := digs[map[string]string{"a": "b", "b": "a"}[tc.from]]
		for _, d := range wantBase {
			enc := strings.ReplaceAll(d, ":", "%3A")
			mounted := false
			for _, r := range reqs {
				if strings.HasPrefix(r, "POST ") && strings.Contains(r, "mount="+enc) || strings.HasPrefix(r, "POST ") && strings.Contains(r, "mount="+d) {
					mounted = true
					if !strings.Contains(r, "from="+tc.from) {
						t.Errorf("%s: base layer mounted from the wrong repository: %s", tc.name, r)
					}
				}
				if (strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "PATCH ")) && (strings.Contains(r, enc) || strings.Contains(r, d)) {
					t.Errorf("%s: base layer uploaded: %s", tc.name, r)
				}
			}
			if !mounted {
				t.Errorf("%s: base layer %s was not mounted", tc.name, d[:19])
			}
			if !rr.has(outRepo, d) {
				t.Errorf("%s: base layer %s missing in the output repository", tc.name, d[:19])
			}
		}
		for _, d := range other {
			if rr.has(outRepo, d) && tc.from != "" {
				// layers of the other base may only appear through the stage view (never pushed)
				t.Errorf("%s: layer of the other base repository ended up in the output: %s", tc.name, d[:19])
			}
		}
		oref, _ := name.ParseReference(host + "/" + outRepo + ":" + tag)
		got, err := remote.Image(oref)
		if err != nil {
			t.Fatal(err)
		}
		if gl, _ := got.Layers(); len(gl) < len(wantBase)+1 {
			t.Errorf("%s: pushed %d layers", tc.name, len(gl))
		}
	}
}
