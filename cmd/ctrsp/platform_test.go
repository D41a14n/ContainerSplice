package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Multi-platform builds (--platform a,b): one image per platform in one OCI index.

// layoutIndex returns the first index stored in the layout at dir.
func layoutIndex(t *testing.T, dir string) v1.ImageIndex {
	t.Helper()
	p, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	im, err := root.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Manifests) == 0 || !im.Manifests[0].MediaType.IsIndex() {
		t.Fatalf("layout holds no index: %+v", im.Manifests)
	}
	idx, err := root.ImageIndex(im.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestMultiPlatformScratchLayout(t *testing.T) {
	df := "FROM scratch\nARG TARGETARCH\nCOPY a.txt /a-${TARGETARCH}\n"
	dir := t.TempDir()
	iid := filepath.Join(dir, "iid")
	code, out, errs, lay := buildIn(t, df, "--platform", "linux/amd64, linux/arm64/v8", "--iidfile", iid, "-t", "example.com/app:1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	idx := layoutIndex(t, lay)
	if d, _ := idx.Digest(); d.String() != out {
		t.Errorf("stdout %s, index %s", out, d)
	}
	if b, _ := os.ReadFile(iid); string(b) != out {
		t.Errorf("iidfile %q, stdout %q", b, out)
	}
	im, _ := idx.IndexManifest()
	if im.MediaType != types.OCIImageIndex || len(im.Manifests) != 2 {
		t.Fatalf("index %s with %d manifests", im.MediaType, len(im.Manifests))
	}
	want := []string{"linux/amd64", "linux/arm64/v8"}
	for i, d := range im.Manifests {
		if d.Platform == nil || d.Platform.String() != want[i] {
			t.Errorf("manifest %d platform %v, want %s", i, d.Platform, want[i])
			continue
		}
		img, err := idx.Image(d.Digest)
		if err != nil {
			t.Fatal(err)
		}
		cf, _ := img.ConfigFile()
		if cf.Platform().String() != want[i] {
			t.Errorf("manifest %d config platform %s", i, cf.Platform())
		}
		ls, _ := img.Layers()
		if len(ls) != 1 {
			t.Errorf("manifest %d: %d layers", i, len(ls))
		}
	}
	// TARGETARCH differs per platform, so the two images differ
	if im.Manifests[0].Digest == im.Manifests[1].Digest {
		t.Error("both platforms built the same image")
	}
	// deterministic: a second build gives the same index digest
	if c2, out2, _, _ := buildIn(t, df, "--platform", "linux/amd64,linux/arm64/v8"); c2 != 0 || out2 != out {
		t.Errorf("not reproducible: %s vs %s", out, out2)
	}
}

func TestMultiPlatformErrors(t *testing.T) {
	for _, tc := range []struct{ plat, want string }{
		{"linux/amd64,linux/amd64", "given twice"},
		{"linux/amd64,", "empty entry"},
		{"linux", "want os/arch"},
	} {
		code, _, errs, _ := buildIn(t, "FROM scratch\n", "--platform", tc.plat)
		if code != 2 || !strings.Contains(errs, tc.want) {
			t.Errorf("%s: exit %d: %s", tc.plat, code, errs)
		}
	}
	var out, errb bytes.Buffer
	code := run([]string{"build", "-f", td("basic.Dockerfile"), "--platform", "linux/amd64,linux/arm64", "-o", "type=docker,dest=x.tar"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "type=docker holds one platform") {
		t.Errorf("tar: exit %d: %s", code, errb.String())
	}
	out.Reset()
	if code := run([]string{"check", "-f", td("basic.Dockerfile"), "--platform", "linux/amd64,linux/arm64"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "2 platform(s)") {
		t.Errorf("check: exit %d: %s %s", code, out.String(), errb.String())
	}
}

// A multi-arch registry base: each platform must start from its own child image,
// and the result is pushed as an index.
func TestMultiPlatformRegistryBasePush(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	var adds []mutate.IndexAddendum
	for _, p := range []v1.Platform{{OS: "linux", Architecture: "amd64"}, {OS: "linux", Architecture: "arm64"}} {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		cf, _ := img.ConfigFile()
		cf = cf.DeepCopy()
		cf.OS, cf.Architecture = p.OS, p.Architecture
		cf.Config.Env = []string{"BASEARCH=" + p.Architecture}
		img, _ = mutate.ConfigFile(img, cf)
		pp := p
		adds = append(adds, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &pp}})
	}
	base := mutate.AppendManifests(empty.Index, adds...)
	ref, _ := name.ParseReference(host + "/base:multi")
	if err := remote.WriteIndex(ref, base, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	ctx := t.TempDir()
	mustWrite(t, filepath.Join(ctx, "a.txt"), "hello\n")
	mustWrite(t, filepath.Join(ctx, "Dockerfile"), "FROM "+host+"/base:multi\nCOPY a.txt /a\n")
	var out, errb bytes.Buffer
	code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--insecure", "--quiet", "--no-base-index",
		"--platform", "linux/amd64,linux/arm64", "--push=" + host + "/out:multi"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	oref, _ := name.ParseReference(host + "/out:multi")
	idx, err := remote.Index(oref)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := idx.Digest(); d.String() != strings.TrimSpace(out.String()) {
		t.Errorf("pushed index %s, stdout %s", d, out.String())
	}
	im, _ := idx.IndexManifest()
	if len(im.Manifests) != 2 {
		t.Fatalf("%d manifests", len(im.Manifests))
	}
	for _, d := range im.Manifests {
		img, err := idx.Image(d.Digest)
		if err != nil {
			t.Fatal(err)
		}
		cf, _ := img.ConfigFile()
		if cf.Architecture != d.Platform.Architecture || !strings.Contains(strings.Join(cf.Config.Env, " "), "BASEARCH="+d.Platform.Architecture) {
			t.Errorf("%s: config arch %s env %v (wrong base child?)", d.Platform, cf.Architecture, cf.Config.Env)
		}
		ls, _ := img.Layers()
		if len(ls) != 2 {
			t.Errorf("%s: %d layers, want base + COPY", d.Platform, len(ls))
		}
	}
}

func TestMultiPlatformBuildPlatformWarning(t *testing.T) {
	df := "ARG BUILDPLATFORM\nFROM --platform=$BUILDPLATFORM scratch\n"
	code, _, errs, _ := buildIn(t, df, "--platform", "linux/amd64,linux/arm64")
	if code != 0 || !strings.Contains(errs, "BUILDPLATFORM/BUILDOS") {
		t.Errorf("exit %d: %s", code, errs)
	}
	if _, _, errs, _ := buildIn(t, df, "--platform", "linux/arm64"); strings.Contains(errs, "BUILDPLATFORM/BUILDOS") {
		t.Errorf("single platform warned: %s", errs)
	}
}
