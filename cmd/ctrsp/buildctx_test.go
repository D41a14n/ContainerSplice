package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
)

// --build-context (D-086). The image is exported with -o type=local so the
// tests can look at its files.

func bcFiles(t *testing.T, df string, args ...string) (int, string, string) {
	t.Helper()
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("main\n"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	out := filepath.Join(t.TempDir(), "fs")
	code, _, errs := runCLI(append([]string{"build", "-o", "type=local,dest=" + out, ctx}, args...)...)
	return code, out, errs
}

func bcOther(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "o.txt"), []byte("other\n"), 0o644)
	os.WriteFile(filepath.Join(d, "ign.txt"), []byte("ignored\n"), 0o644)
	os.WriteFile(filepath.Join(d, ".dockerignore"), []byte("ign.txt\n"), 0o644)
	return d
}

func exists(dir, p string) bool { _, err := os.Lstat(filepath.Join(dir, p)); return err == nil }

func TestBuildContextDirectory(t *testing.T) {
	other := bcOther(t)
	// COPY --from=<directory>: its own .dockerignore applies (probe E3)
	code, out, errs := bcFiles(t, "FROM scratch\nCOPY --from=oth / /o/\nCOPY a.txt /\n", "--build-context", "oth="+other)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for p, want := range map[string]bool{"o/o.txt": true, "o/.dockerignore": true, "o/ign.txt": false, "a.txt": true} {
		if exists(out, p) != want {
			t.Errorf("%s exists=%v, want %v", p, !want, want)
		}
	}
	// ".." cannot leave the context directory: "/../<parent>/secret" stays inside it
	secret := filepath.Join(filepath.Dir(other), "secret.txt")
	os.WriteFile(secret, []byte("s"), 0o644)
	code, out, errs = bcFiles(t, "FROM scratch\nCOPY --from=oth /../../../../"+filepath.Base(filepath.Dir(other))+"/secret.txt /s\n", "--build-context", "oth="+other)
	if code == 0 || exists(out, "s") {
		t.Errorf("escape through ..: exit %d %s", code, errs)
	}
	// FROM <directory>: the directory's files on an empty image (probe E4)
	code, out, errs = bcFiles(t, "FROM oth\nCOPY a.txt /\n", "--build-context", "oth="+other)
	if code != 0 || !exists(out, "o.txt") || !exists(out, "a.txt") || exists(out, "ign.txt") {
		t.Errorf("FROM directory: exit %d %s", code, errs)
	}
	// a context replaces a stage of the same name (probe E5); BuildKit then
	// leaves WorkingDir unset, while a plain FROM <directory> gets "/" (probe T34)
	code, out, errs = bcFiles(t, "FROM scratch AS foo\nCOPY a.txt /fromstage\nFROM foo\n", "--build-context", "foo="+other)
	if code != 0 || exists(out, "fromstage") || !exists(out, "o.txt") {
		t.Errorf("context over stage: exit %d %s", code, errs)
	}
	for df, want := range map[string]string{"FROM scratch AS foo\nFROM foo\n": "", "FROM foo\n": "/"} {
		ctx := t.TempDir()
		os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
		lay := filepath.Join(t.TempDir(), "l")
		if code, _, errs := runCLI("build", "--layout", lay, "--build-context", "foo="+other, ctx); code != 0 {
			t.Fatalf("%q: exit %d %s", df, code, errs)
		}
		cf, err := layoutImage(t, lay).ConfigFile()
		if err != nil || cf.Config.WorkingDir != want {
			t.Errorf("%q: WorkingDir %q, want %q (%v)", df, cf.Config.WorkingDir, want, err)
		}
	}
	// case (probe T37): COPY --from=Builder names the stage "builder" in any case,
	// and a context "builder" replaces that stage, so the context is used
	code, out, errs = bcFiles(t, "FROM scratch AS builder\nCOPY a.txt /fromstage\nFROM scratch\nCOPY --from=Builder o.txt /x\n", "--build-context", "builder="+other)
	if code != 0 || !exists(out, "x") {
		t.Errorf("COPY --from=Builder with stage and context: exit %d %s", code, errs)
	}
	// without such a stage an upper-case value does not match the context (an error, as in BuildKit)
	if code, _, errs := bcFiles(t, "FROM scratch\nCOPY --from=OTH o.txt /x\n", "--build-context", "oth="+other); code != 1 || !strings.Contains(errs, "COPY --from=OTH is neither an earlier stage nor a valid image reference") {
		t.Errorf("COPY --from=OTH without a stage: exit %d %s", code, errs)
	}
	// a relative directory is relative to the working directory (probe E8)
	t.Chdir(filepath.Dir(other))
	if code, out, errs := bcFiles(t, "FROM scratch\nCOPY --from=oth o.txt /\n", "--build-context", "oth="+filepath.Base(other)); code != 0 || !exists(out, "o.txt") {
		t.Errorf("relative directory: exit %d %s", code, errs)
	}
}

func TestBuildContextImage(t *testing.T) {
	// an OCI layout context, built by ctrsp
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "lib.txt"), []byte("lib\n"), 0o644)
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nCOPY lib.txt /lib/lib.txt\nENV FROMCTX=yes\n"), 0o644)
	lay := filepath.Join(t.TempDir(), "lay")
	if code, _, errs := runCLI("build", "--layout", lay, src); code != 0 {
		t.Fatalf("layout: exit %d %s", code, errs)
	}
	code, out, errs := bcFiles(t, "FROM scratch\nCOPY --from=lib /lib/lib.txt /copied\n", "--build-context", "lib=oci-layout://"+lay)
	if code != 0 || !exists(out, "copied") {
		t.Errorf("COPY --from=<oci-layout>: exit %d %s", code, errs)
	}
	code, out, errs = bcFiles(t, "FROM base\nCOPY a.txt /\n", "--build-context", "base=oci-layout://"+lay)
	if code != 0 || !exists(out, "lib/lib.txt") || !exists(out, "a.txt") {
		t.Errorf("FROM <oci-layout>: exit %d %s", code, errs)
	}
	// a registry image; the name matches as a normalised reference (probe E1/E2)
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	if code, _, errs := runCLI("build", "--push="+host+"/lib:1", "--insecure", src); code != 0 {
		t.Fatalf("push: exit %d %s", code, errs)
	}
	code, out, errs = bcFiles(t, "FROM docker.io/library/alpine:latest\nCOPY a.txt /\n", "--insecure", "--build-context", "alpine=docker-image://"+host+"/lib:1")
	if code != 0 || !exists(out, "lib/lib.txt") {
		t.Errorf("FROM alpine replaced by docker-image: exit %d %s", code, errs)
	}
}

func TestBuildContextErrors(t *testing.T) {
	other := bcOther(t)
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY --from=oth o.txt /\n"), 0o644)
	for want, v := range map[string]string{
		"lower-case image reference": "Oth=" + other,
		"want NAME=VALUE":            "oth",
		"remote contexts":            "oth=https://example.com/x.tar",
		"remote contexts (git@":      "oth=git@github.com:a/b.git",
		"bake feature":               "oth=target:base",
		"is not a directory":         "oth=" + filepath.Join(other, "o.txt"),
		"is not an OCI layout":       "oth=oci-layout://" + other,
		"could not parse reference":  "oth=docker-image://Bad Ref",
	} {
		if code, _, errs := runCLI("build", "-o", "type=local,dest="+t.TempDir(), "--build-context", v, ctx); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d %q (want %q)", v, code, errs, want)
		}
	}
	if code, _, errs := runCLI("build", "--layout", t.TempDir(), "--build-context", "oth="+other, "--build-context", "oth="+other, ctx); code != 2 || !strings.Contains(errs, "given twice") {
		t.Errorf("twice: exit %d %q", code, errs)
	}
	// check knows contexts too (no "external image is not supported" error), and warns about unused ones
	code, out, errs := runCLI("check", "-f", filepath.Join(ctx, "Dockerfile"), "--build-context", "oth="+other, "--build-context", "spare="+other)
	if code != 0 || !strings.Contains(out, "OK") || !strings.Contains(errs, "--build-context spare is not used") || strings.Contains(errs, "--build-context oth") {
		t.Errorf("check: exit %d %q %q", code, out, errs)
	}
	// --strict: an image context read by COPY --from must be pinned by digest
	if code, _, errs := runCLI("check", "--strict", "-f", filepath.Join(ctx, "Dockerfile"), "--build-context", "oth=docker-image://example.com/x:1"); code != 1 || !strings.Contains(errs, "not pinned by digest") {
		t.Errorf("strict: exit %d %q", code, errs)
	}
}
