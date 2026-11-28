package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Gate run 3 / D-026: for scratch-based and multi-stage builds the digest of
// --push equals the digest of --layout (and the digest printed), and every
// media type in the pushed manifest is an OCI type.
func TestPushedDigestEqualsLayoutDigest(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for name_, df := range map[string]string{
		"scratch copy":    "FROM scratch\nCOPY a.txt /opt/a.txt\nCMD [\"/x\"]\n",
		"scratch workdir": "FROM scratch\nWORKDIR /w/x\nCOPY a.txt .\n",
		"multistage":      "FROM scratch AS s\nCOPY a.txt /out/a.txt\nFROM scratch\nCOPY --from=s /out /app\n",
		"stage as base":   "FROM scratch AS s\nCOPY a.txt /a\nFROM s\nCOPY a.txt /b\n",
		"chmod special":   "FROM scratch\nCOPY --chmod=4755 a.txt /bin/a\n",
	} {
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		var out1, out2, errb strings.Builder
		lay := filepath.Join(t.TempDir(), "o")
		if c := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, &out1, &errb); c != 0 {
			t.Fatalf("%s: layout exit %d %s", name_, c, errb.String())
		}
		ref := host + "/t" + strings.ReplaceAll(name_, " ", "") + ":v1"
		if c := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + ref, "--insecure"}, &out2, &errb); c != 0 {
			t.Fatalf("%s: push exit %d %s", name_, c, errb.String())
		}
		pushed, layout := strings.TrimSpace(out2.String()), strings.TrimSpace(out1.String())
		if pushed != layout {
			t.Errorf("%s: pushed %s != layout %s", name_, pushed, layout)
		}
		r, _ := name.ParseReference(ref)
		img, err := remote.Image(r)
		if err != nil {
			t.Fatal(err)
		}
		if d, _ := img.Digest(); d.String() != pushed {
			t.Errorf("%s: registry serves %s, printed %s", name_, d, pushed)
		}
		if raw, _ := img.RawManifest(); !strings.Contains(string(raw), string(types.OCIManifestSchema1)) || strings.Contains(string(raw), "docker.") {
			t.Errorf("%s: pushed manifest is not pure OCI: %s", name_, raw)
		}
	}
}

// KD-011 (intentional, D-026): --chmod=000 does not turn the implicit parent
// directory into 0000.
func TestChmodZeroLeavesImplicitParentUsable(t *testing.T) {
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY --chmod=000 a.txt /etc/locked.txt\n", nil)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	got := lastLayer(t, lay)
	if got["etc/locked.txt"] != 0 || got["etc"] != 0o755 {
		t.Errorf("file %o parent %o, want 0 and 0755", got["etc/locked.txt"], got["etc"])
	}
}
