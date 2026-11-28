package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
)

// COPY --from=<image> (D-090).

func TestCopyFromImage(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	// a two-platform source image whose /arch.txt differs per platform
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "amd64.txt"), []byte("amd64\n"), 0o644)
	os.WriteFile(filepath.Join(src, "arm64.txt"), []byte("arm64\n"), 0o644)
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nARG TARGETARCH\nCOPY ${TARGETARCH}.txt /arch.txt\n"), 0o644)
	code, idx, errs := runCLI("build", "--platform", "linux/amd64,linux/arm64", "--push="+host+"/tools:1", "--insecure", src)
	if code != 0 {
		t.Fatalf("source: exit %d %s", code, errs)
	}
	idx = strings.TrimSpace(idx)

	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY --from="+host+"/tools:1 /arch.txt /from-image\n"), 0o644)
	out := filepath.Join(t.TempDir(), "fs")
	if code, _, errs := runCLI("build", "--insecure", "--platform", "linux/amd64,linux/arm64", "-o", "type=local,dest="+out, ctx); code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	for p, want := range map[string]string{"linux_amd64": "amd64\n", "linux_arm64": "arm64\n"} {
		if b, err := os.ReadFile(filepath.Join(out, p, "from-image")); err != nil || string(b) != want {
			t.Errorf("%s: %q %v, want %q (each platform reads its own image)", p, b, err, want)
		}
	}
	// --strict needs a digest; with one it builds
	if code, _, errs := runCLI("check", "--strict", "-f", filepath.Join(ctx, "Dockerfile")); code != 1 || !strings.Contains(errs, "not pinned by digest") {
		t.Errorf("strict: exit %d %s", code, errs)
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY --from="+host+"/tools@"+idx+" /arch.txt /from-image\n"), 0o644)
	lay := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "--strict", "--insecure", "--provenance=true", "--layout", lay, ctx); code != 0 {
		t.Fatalf("pinned: exit %d %s", code, errs)
	}
	// provenance lists the image, with the digest it was pinned to
	_, _, sts := provIndex(t, lay)
	for _, s := range sts {
		deps, _ := get(s, "predicate", "buildDefinition", "resolvedDependencies").([]any)
		if len(deps) != 1 || get(deps[0], "digest", "sha256") != strings.TrimPrefix(idx, "sha256:") {
			t.Errorf("dependencies %v, want the tools index %s", deps, idx)
		}
	}
	// a stage defined later is an error (as BuildKit), not an image
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch AS a\nCOPY --from=b /x /x\nFROM scratch AS b\n"), 0o644)
	if code, _, errs := runCLI("check", "-f", filepath.Join(ctx, "Dockerfile")); code != 1 || !strings.Contains(errs, "defined after this stage") {
		t.Errorf("later stage: exit %d %s", code, errs)
	}
}

// Review finding on PR #153: --exclude and --parents were silently ignored for
// an image or image-context source; they are refused, as for a stage. Local
// paths and scratch are not image references.
func TestCopyFromImageRefusals(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "d"), 0o755)
	os.WriteFile(filepath.Join(src, "d", "keep.txt"), []byte("k"), 0o644)
	os.WriteFile(filepath.Join(src, "d", "skip.log"), []byte("s"), 0o644)
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nCOPY d /d\n"), 0o644)
	if code, _, errs := runCLI("build", "--push="+host+"/src:1", "--insecure", src); code != 0 {
		t.Fatalf("source: %d %s", code, errs)
	}
	for _, from := range []string{"--from=" + host + "/src:1", "--from=ctximg"} {
		for _, flag := range []string{"--exclude=*.log /d /out/", "--parents /d/keep.txt /out/"} {
			ctx := t.TempDir()
			os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY "+from+" "+flag+"\n"), 0o644)
			code, _, errs := runCLI("build", "--insecure", "--build-context", "ctximg=docker-image://"+host+"/src:1", "-o", "type=local,dest="+t.TempDir(), ctx)
			if code == 0 || !strings.Contains(errs, "--parents/--exclude is not wired") {
				t.Errorf("COPY %s %s: exit %d %s", from, flag, code, errs)
			}
		}
	}
	for from, want := range map[string]string{
		"/some/layout": "a local OCI layout needs --build-context",
		"./rel":        "a local OCI layout needs --build-context",
		"scratch":      "scratch is the empty image",
	} {
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY --from="+from+" /x /x\n"), 0o644)
		if code, _, errs := runCLI("check", "-f", filepath.Join(ctx, "Dockerfile")); code != 1 || !strings.Contains(errs, want) {
			t.Errorf("--from=%s: exit %d %s", from, code, errs)
		}
	}
}
