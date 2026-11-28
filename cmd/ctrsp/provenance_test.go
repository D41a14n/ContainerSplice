package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"containersplice.org/containersplice/internal/image"
)

// --provenance (D-088): layout of the index, content of the statement,
// reproducibility, refusals.

// provIndex returns the image index a --layout build wrote (the layout's
// index.json points at it) and the parsed statements, keyed by the digest of
// the image they attest.
func provIndex(t *testing.T, lay string) (*v1.IndexManifest, v1.ImageIndex, map[string]map[string]any) {
	t.Helper()
	p, err := layout.FromPath(lay)
	if err != nil {
		t.Fatal(err)
	}
	outer, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	om, _ := outer.IndexManifest()
	idx, err := outer.ImageIndex(om.Manifests[0].Digest)
	if err != nil {
		t.Fatalf("layout does not hold an index: %v", err)
	}
	im, _ := idx.IndexManifest()
	st := map[string]map[string]any{}
	for _, d := range im.Manifests {
		if d.Annotations["vnd.docker.reference.type"] != "attestation-manifest" {
			continue
		}
		att, err := idx.Image(d.Digest)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := att.Manifest()
		if m.ArtifactType != "application/vnd.docker.attestation.manifest.v1+json" || m.Subject == nil ||
			m.Subject.Digest.String() != d.Annotations["vnd.docker.reference.digest"] ||
			string(m.Config.MediaType) != "application/vnd.oci.empty.v1+json" || string(m.Config.Data) != "{}" ||
			d.Platform == nil || d.Platform.OS != "unknown" || len(m.Layers) != 1 ||
			m.Layers[0].Annotations["in-toto.io/predicate-type"] != "https://slsa.dev/provenance/v1" {
			t.Errorf("attestation manifest not in buildx's layout: %+v / %+v", d, m)
		}
		l, err := att.LayerByDigest(m.Layers[0].Digest)
		if err != nil {
			t.Fatal(err)
		}
		rc, _ := l.Compressed()
		b, _ := io.ReadAll(rc)
		rc.Close()
		var s map[string]any
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		st[m.Subject.Digest.String()] = s
	}
	return im, idx, st
}

func get(m any, path ...string) any {
	for _, p := range path {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = mm[p]
	}
	return m
}

func TestProvenanceLayout(t *testing.T) {
	ctx, _ := cliCtx(t)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nARG SECRETISH=x\nCOPY a.txt /a\n"), 0o644)
	lay := filepath.Join(t.TempDir(), "o")
	code, out, errs := runCLI("build", "--provenance=true", "--build-arg", "SECRETISH=hunter2", "-t", "r.example/app:1", "--layout", lay, ctx)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	im, _, sts := provIndex(t, lay)
	if len(im.Manifests) != 2 || strings.TrimSpace(out) == "" {
		t.Fatalf("want image + attestation, got %d manifests", len(im.Manifests))
	}
	img := im.Manifests[0].Digest.String()
	s := sts[img]
	if s == nil {
		t.Fatalf("no statement for the image %s", img)
	}
	if s["_type"] != "https://in-toto.io/Statement/v1" || s["predicateType"] != "https://slsa.dev/provenance/v1" ||
		get(s, "predicate", "buildDefinition", "buildType") != ctrspBuildType ||
		get(s, "predicate", "runDetails", "builder", "id") != ctrspBuilderID {
		t.Errorf("statement header: %v", s)
	}
	subj, _ := s["subject"].([]any)
	if len(subj) != 1 || get(subj[0], "name") != "pkg:docker/r.example/app@1?platform=linux%2Famd64" ||
		get(subj[0], "digest", "sha256") != strings.TrimPrefix(img, "sha256:") {
		t.Errorf("subject %v", subj)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "startedOn") {
		t.Errorf("min mode must not record build args or timestamps: %s", b)
	}
	// reproducible: the same build gives the same index digest
	_, out2, _ := runCLI("build", "--provenance=true", "--build-arg", "SECRETISH=hunter2", "-t", "r.example/app:1", "--layout", filepath.Join(t.TempDir(), "o"), ctx)
	if out != out2 {
		t.Errorf("not reproducible: %q vs %q", out, out2)
	}
	// max mode records the build args and the Dockerfile digest
	lay = filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "--provenance=mode=max", "--build-arg", "SECRETISH=hunter2", "--layout", lay, ctx); code != 0 {
		t.Fatalf("max: exit %d %s", code, errs)
	}
	_, _, sts = provIndex(t, lay)
	for _, s := range sts {
		if get(s, "predicate", "buildDefinition", "externalParameters", "request", "args", "build-arg:SECRETISH") != "hunter2" ||
			!strings.HasPrefix(get(s, "predicate", "buildDefinition", "internalParameters", "dockerfileDigest").(string), "sha256:") {
			t.Errorf("max statement: %v", s)
		}
		if subj, _ := s["subject"].([]any); len(subj) != 0 {
			t.Errorf("no names, no subjects (as buildx): %v", subj)
		}
	}
}

func TestProvenanceDependencies(t *testing.T) {
	// an OCI layout base and a registry base, two platforms
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "b.txt"), []byte("b\n"), 0o644)
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nCOPY b.txt /b\n"), 0o644)
	baseLay := filepath.Join(t.TempDir(), "baselay")
	if code, _, errs := runCLI("build", "--layout", baseLay, src); code != 0 {
		t.Fatalf("base: %d %s", code, errs)
	}
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	code, out, errs := runCLI("build", "--push="+host+"/base:1", "--insecure", "--platform", "linux/amd64,linux/arm64", src)
	if code != 0 {
		t.Fatalf("push base: %d %s", code, errs)
	}
	ref, _ := name.ParseReference(host + "/base:1")
	idx, err := remote.Index(ref)
	if err != nil {
		t.Fatal(err)
	}
	idxDigest, _ := idx.Digest() // the base is a two-platform index: buildx records ITS digest
	if idxDigest.String() != strings.TrimSpace(out) {
		t.Fatalf("index digest %s, printed %s", idxDigest, out)
	}
	// buildx 0.30.1's forms (measured, review finding on PR #147): @tag without digest=, digest= for a digest
	// reference, both for name:tag@digest; the digest field is what the reference resolved to
	for from, wantURI := range map[string]string{
		host + "/base:1":                       "pkg:docker/" + host + "/base@1?platform=linux%2Famd64",
		host + "/base@" + idxDigest.String():   "pkg:docker/" + host + "/base?digest=" + idxDigest.String() + "&platform=linux%2Famd64",
		host + "/base:1@" + idxDigest.String(): "pkg:docker/" + host + "/base@1?digest=" + idxDigest.String() + "&platform=linux%2Famd64",
	} {
		ctx, _ := cliCtx(t)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+filepath.ToSlash(baseLay)+" AS one\nFROM "+from+"\nCOPY --from=one /b /b2\n"), 0o644)
		lay := filepath.Join(t.TempDir(), "o")
		if code, _, errs := runCLI("build", "--provenance=mode=min", "--insecure", "--platform", "linux/amd64", "--layout", lay, ctx); code != 0 {
			t.Fatalf("%s: exit %d %s", from, code, errs)
		}
		_, _, sts := provIndex(t, lay)
		for _, s := range sts {
			deps, _ := get(s, "predicate", "buildDefinition", "resolvedDependencies").([]any)
			if len(deps) != 2 || !strings.HasPrefix(get(deps[0], "uri").(string), "oci-layout:baselay?digest=") ||
				get(deps[1], "uri") != wantURI || get(deps[1], "digest", "sha256") != idxDigest.Hex {
				t.Errorf("FROM %s: dependencies %v, want %s with %s", from, deps, wantURI, idxDigest.Hex)
			}
		}
	}
	// two platforms: one attestation per image
	lay := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "--provenance=true", "--platform", "linux/amd64,linux/arm64", "--layout", lay, src); code != 0 {
		t.Fatalf("multi: %d %s", code, errs)
	}
	im, _, sts := provIndex(t, lay)
	if len(im.Manifests) != 4 || len(sts) != 2 {
		t.Errorf("two platforms: %d manifests, %d statements", len(im.Manifests), len(sts))
	}
	// pushing: the registry holds the index with the attestation
	code, out, errs = runCLI("build", "--provenance=true", "--push="+host+"/app:p", "--insecure", src)
	if code != 0 {
		t.Fatalf("push: %d %s", code, errs)
	}
	pref, _ := name.ParseReference(host + "/app:p")
	pidx, err := remote.Index(pref)
	if err != nil {
		t.Fatalf("pushed provenance is not an index: %v", err)
	}
	pm, _ := pidx.IndexManifest()
	if d, _ := pidx.Digest(); len(pm.Manifests) != 2 || d.String() != strings.TrimSpace(out) {
		t.Errorf("pushed index %v, printed %q", pm.Manifests, out)
	}
}

func TestProvenanceRefusals(t *testing.T) {
	ctx, df := cliCtx(t)
	for want, args := range map[string][]string{
		"-o type=docker cannot hold one":          {"-o", "type=docker,dest=x.tar", "--provenance=true"},
		"type=local/tar":                          {"-o", "type=local,dest=x", "--provenance=true"},
		"supported are true, mode=min, mode=max":  {"--layout", "x", "--provenance=mode=full"},
		"supported are true, mode=min, mode=max ": {"--layout", "x", "--provenance=version=v0.2"},
		"write --provenance=false":                {"--layout", "x", "--provenance", "false"},
		"--sbom=true is not supported":            {"--layout", "x", "--sbom=true"},
	} {
		if code, _, errs := runCLI(append([]string{"build", "-f", df}, append(args, ctx)...)...); code != 2 || !strings.Contains(errs, strings.TrimSpace(want)) {
			t.Errorf("%v: exit %d %q (want %q)", args, code, errs, want)
		}
	}
}

// One build never sees two images under one tag: the first resolution of a
// reference is reused (review finding on PR #147). image.ResolvedDigest gives
// what the build used even after the tag moved.
func TestProvenanceTagMovedDuringBuild(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nLABEL v=1\n"), 0o644)
	_, first, _ := runCLI("build", "--push="+host+"/moving:t", "--insecure", src)
	ref := host + "/moving:t"
	if _, err := image.Open(ref, image.RemoteOptions{Insecure: true}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nLABEL v=2\n"), 0o644)
	_, second, _ := runCLI("build", "--push="+ref, "--insecure", src) // the tag moves
	if first == second {
		t.Fatal("the tag did not move")
	}
	h, err := image.ResolvedDigest(ref, image.RemoteOptions{Insecure: true})
	if err != nil || h.String() != strings.TrimSpace(first) {
		t.Errorf("resolved %v %v, want the first digest %s", h, err, first)
	}
	img, _ := image.Open(ref, image.RemoteOptions{Insecure: true})
	if d, _ := img.Digest(); d.String() != strings.TrimSpace(first) {
		t.Errorf("a second Open in the same process read %s, want %s", d, first)
	}
}

// The package URLs are BuildKit's: the expected values below were produced by
// github.com/moby/buildkit@v0.34.1 util/purl.RefToPURL (the code buildx 0.30.1
// runs), run once in a throwaway module on 2026-11-19 (review finding on PR
// #147: Docker Hub names are written in their familiar form).
func TestRefToPURLAsBuildKit(t *testing.T) {
	d := "sha256:b1147c6fa8ee9445a65ad0493fbaa91b89e4c3a75b2120018fa66413b826d0a0"
	for ref, want := range map[string]string{
		"alpine":                              "pkg:docker/alpine@latest?platform=linux%2Famd64",
		"alpine:3.20":                         "pkg:docker/alpine@3.20?platform=linux%2Famd64",
		"docker.io/library/alpine:3.20":       "pkg:docker/alpine@3.20?platform=linux%2Famd64",
		"index.docker.io/library/alpine:3.20": "pkg:docker/alpine@3.20?platform=linux%2Famd64",
		"library/alpine:3.20":                 "pkg:docker/alpine@3.20?platform=linux%2Famd64",
		"user/app:1":                          "pkg:docker/user/app@1?platform=linux%2Famd64",
		"docker.io/user/app":                  "pkg:docker/user/app@latest?platform=linux%2Famd64",
		"localhost:5000/base:multi":           "pkg:docker/localhost:5000/base@multi?platform=linux%2Famd64",
		"localhost:5000/base@" + d:            "pkg:docker/localhost:5000/base?digest=" + d + "&platform=linux%2Famd64",
		"localhost:5000/base:multi@" + d:      "pkg:docker/localhost:5000/base@multi?digest=" + d + "&platform=linux%2Famd64",
		"ghcr.io/org/sub/img:v1.2":            "pkg:docker/ghcr.io/org/sub/img@v1.2?platform=linux%2Famd64",
		"alpine@" + d:                         "pkg:docker/alpine?digest=" + d + "&platform=linux%2Famd64",
	} {
		if got, err := refToPURL(ref, "linux/amd64"); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", ref, got, err, want)
		}
	}
	for _, c := range []struct {
		p    v1.Platform
		want string
	}{
		{v1.Platform{OS: "linux", Architecture: "amd64"}, "linux/amd64"},
		{v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}, "linux/arm64"},
		{v1.Platform{OS: "linux", Architecture: "arm"}, "linux/arm/v7"},
		{v1.Platform{OS: "linux", Architecture: "arm", Variant: "v6"}, "linux/arm/v6"},
	} {
		if got := normPlatform(&c.p); got != c.want {
			t.Errorf("%v: %q, want %q", c.p, got, c.want)
		}
	}
}
