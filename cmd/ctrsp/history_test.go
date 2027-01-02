package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// annotatedBase is an OCI layout image with one layer (/etc/) and manifest
// annotations that describe the base itself, as official images carry them.
func annotatedBase(t *testing.T) (dir string, digest v1.Hash) {
	t.Helper()
	base, err := image.Open("scratch", image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if base, err = image.AppendFiles(base, []image.FileSpec{{Mkdir: true, Dest: "/etc"}}, image.AppendOptions{Comment: "base"}); err != nil {
		t.Fatal(err)
	}
	if base, err = image.ToOCI(base); err != nil {
		t.Fatal(err)
	}
	base = mutate.Annotations(base, map[string]string{
		"org.opencontainers.image.version":  "3.20.10",
		"org.opencontainers.image.revision": "abc",
		"org.opencontainers.image.source":   "https://example.org/base.git",
	}).(v1.Image)
	if digest, err = base.Digest(); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(t.TempDir(), "base")
	if err := image.WriteLayout(base, dir); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(dir), digest
}

func buildLayout(t *testing.T, ctx, df string, env ...string) (v1.Image, []byte) {
	t.Helper()
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		t.Setenv(k, v)
	}
	if err := os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if code, _, errs := runCLI("build", "-q", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", out, ctx); code != 0 {
		t.Fatalf("build: exit %d: %s", code, errs)
	}
	return msImage(t, out), []byte(df)
}

func TestHistoryOneEntryPerInstructionLikeDocker(t *testing.T) {
	baseDir, _ := annotatedBase(t)
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("hello\n"), 0o644)
	df := "FROM " + baseDir + "\nARG V=1\nENV A=1 B=two\nLABEL k=v\nUSER 10:20\nEXPOSE 8080 53/udp\n" +
		"WORKDIR /etc\nWORKDIR /app\nCOPY --chown=1:2 --chmod=644 a.txt ./\nCOPY <<EOT /h.txt\nhi\nEOT\n" +
		"SHELL [\"/bin/sh\",\"-eu\",\"-c\"]\nHEALTHCHECK --interval=30s --timeout=3s CMD true\nONBUILD COPY x /x\nCMD echo hi\n"
	img, _ := buildLayout(t, ctx, df, "SOURCE_DATE_EPOCH=86400")
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	h := cf.History[1:] // [0] is the base's own entry
	want := []struct {
		text    string
		empty   bool
		comment string
	}{
		{"ARG V=1", true, ""},
		{"ENV A=1 B=two", true, ""},
		{"LABEL k=v", true, ""},
		{"USER 10:20", true, ""},
		{"EXPOSE [53/udp 8080/tcp]", true, ""},
		{"WORKDIR /etc", true, ": directory exists, no layer"},
		{"WORKDIR /app", false, ": 1 directory"},
		{"COPY --chown=1:2 --chmod=644 a.txt ./", false, ": 1 file, 6 bytes"},
		{"COPY <<EOT /h.txt", false, ": 1 file, 3 bytes"},
		{"SHELL [/bin/sh -eu -c]", true, ""},
		{`HEALTHCHECK &{["CMD-SHELL" "true"] "30s" "3s" "0s" "0s" '\x00'}`, true, ""},
		{"ONBUILD COPY x /x", true, ": trigger stored, runs in images built on this one"}, // ctrsp only (KD-019)
		{`CMD ["/bin/sh" "-eu" "-c" "echo hi"]`, true, ""},
	}
	if len(h) != len(want) {
		t.Fatalf("%d entries, want %d: %+v", len(h), len(want), h)
	}
	epoch := time.Unix(86400, 0).UTC()
	for i, w := range want {
		if h[i].CreatedBy != w.text || h[i].EmptyLayer != w.empty || h[i].Comment != historyTool()+w.comment || !h[i].Created.Time.Equal(epoch) {
			t.Errorf("entry %d: %+v, want %q empty=%v comment %q", i, h[i], w.text, w.empty, historyTool()+w.comment)
		}
	}
	ls, _ := img.Layers()
	if len(ls) != 4 { // base + WORKDIR /app + 2 COPY: WORKDIR /etc adds none (KD-018)
		t.Errorf("%d layers, want 4", len(ls))
	}
	if !cf.Created.Time.Equal(epoch) {
		t.Errorf("config created %v, want the epoch %v (not the base's date)", cf.Created.Time, epoch)
	}
}

func TestBuildAnnotations(t *testing.T) {
	baseDir, baseDigest := annotatedBase(t)
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("x"), 0o644)
	img, df := buildLayout(t, ctx, "FROM "+baseDir+" AS b\nCOPY a.txt /a\nFROM b\nCOPY a.txt /b\n")
	m, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"org.opencontainers.image.version", "org.opencontainers.image.revision", "org.opencontainers.image.source"} {
		if v, ok := m.Annotations[k]; ok {
			t.Errorf("base annotation %s=%q carried into the new image", k, v)
		}
	}
	if got := m.Annotations[annBaseDigest]; got != baseDigest.String() {
		t.Errorf("%s = %q, want the base manifest digest %s (through FROM b)", annBaseDigest, got, baseDigest)
	}
	if got, ok := m.Annotations[annBaseName]; ok {
		t.Errorf("%s = %q for an OCI layout base, want none", annBaseName, got)
	}
	if got, want := m.Annotations[annDockerfileDigest], fmt.Sprintf("sha256:%x", sha256.Sum256(df)); got != want {
		t.Errorf("%s = %q, want %q", annDockerfileDigest, got, want)
	}
	// scratch: no base annotations; --annotation overrides ctrsp's own
	out := filepath.Join(t.TempDir(), "o2")
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY a.txt /a\n"), 0o644)
	if code, _, errs := runCLI("build", "-q", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", out,
		"--annotation", annDockerfileDigest+"=mine", ctx); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	m2, _ := msImage(t, out).Manifest()
	if _, ok := m2.Annotations[annBaseDigest]; ok || m2.Annotations[annDockerfileDigest] != "mine" {
		t.Errorf("scratch annotations: %v", m2.Annotations)
	}
}

func TestRemoveOwnAnnotations(t *testing.T) {
	baseDir, _ := annotatedBase(t)
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+baseDir+"\nCOPY a.txt /a\n"), 0o644)
	out := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "-q", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", out,
		"--annotation", annDockerfileDigest+"=", "--annotation", "other.key=", ctx); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	m, err := msImage(t, out).Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Annotations[annDockerfileDigest]; ok {
		t.Errorf("%s = %q, want it removed by an empty --annotation value", annDockerfileDigest, v)
	}
	if _, ok := m.Annotations[annBaseDigest]; !ok {
		t.Errorf("%s removed too; only the emptied key may go", annBaseDigest)
	}
	if v, ok := m.Annotations["other.key"]; !ok || v != "" {
		t.Errorf("other.key = %q %v, want an empty value kept (as docker buildx)", v, ok)
	}
}

func TestBaseRefName(t *testing.T) {
	for in, want := range map[string]string{
		"alpine:3.20":                             "docker.io/library/alpine:3.20",
		"alpine":                                  "docker.io/library/alpine:latest",
		"alpine:3.20@sha256:" + hex64("a"):        "docker.io/library/alpine:3.20@sha256:" + hex64("a"),
		"alpine@sha256:" + hex64("b"):             "docker.io/library/alpine@sha256:" + hex64("b"),
		"localhost:5000/r/x@sha256:" + hex64("c"): "localhost:5000/r/x@sha256:" + hex64("c"),
		"localhost:5000/r/x":                      "localhost:5000/r/x:latest",
		"ghcr.io/o/r:1":                           "ghcr.io/o/r:1",
		"localhost:5000/r/x:t":                    "localhost:5000/r/x:t",
		"":                                        "",
	} {
		if got := baseRefName(in); got != want {
			t.Errorf("baseRefName(%q) = %q, want %q", in, got, want)
		}
	}
}

func hex64(c string) string { return strings.Repeat(c, 64) }

func TestStepHistoryTextDockerForms(t *testing.T) {
	def := "2"
	for _, c := range []struct {
		step dockerfile.Step
		want string
	}{
		{dockerfile.ArgStep{Name: "A", Default: &def}, "ARG A=2"},
		{dockerfile.ArgStep{Name: "B"}, "ARG B"},
		{dockerfile.VolumeStep{Paths: []string{"/data"}}, "VOLUME [/data]"},
		{dockerfile.StopSignalStep{Signal: "SIGTERM"}, "STOPSIGNAL SIGTERM"},
		{dockerfile.MaintainerStep{Name: "X <x@y>"}, "MAINTAINER X <x@y>"},
		{dockerfile.HealthcheckStep{None: true}, `HEALTHCHECK &{["NONE"] "0s" "0s" "0s" "0s" '\x00'}`},
		{dockerfile.HealthcheckStep{Test: []string{"CMD-SHELL", "x"}, Retries: 3}, `HEALTHCHECK &{["CMD-SHELL" "x"] "0s" "0s" "0s" "0s" '\x03'}`},
		{dockerfile.EntrypointStep{Cmd: []string{"echo a"}, Shell: true}, `ENTRYPOINT ["/bin/sh" "-c" "echo a"]`},
		{dockerfile.CmdStep{Cmd: []string{"x", "y z"}}, `CMD ["x" "y z"]`},
		{dockerfile.CopyStep{FileOp: dockerfile.FileOp{Sources: []string{"a", "b"}, Dest: "/d/", Link: true, Exclude: []string{"*.md"}}, From: "s"}, "COPY a b /d/"},
		{dockerfile.CopyStep{FileOp: dockerfile.FileOp{Sources: []string{"dir/b.txt"}, Dest: "/p/"}, Parents: true}, "COPY --parents dir/b.txt /p/"},
		{dockerfile.CopyStep{FileOp: dockerfile.FileOp{Sources: []string{"f"}, Dest: "/p/", Chown: "1", Chmod: "0640"}, Parents: true}, "COPY --parents --chown=1 --chmod=0640 f /p/"},
		{dockerfile.AddStep{FileOp: dockerfile.FileOp{Sources: []string{"a"}, Dest: "/a", Chmod: "644"}}, "ADD --chmod=644 a /a"},
	} {
		if got, ok := stepHistoryText(c.step, "/", nil); !ok || got != c.want {
			t.Errorf("%T: %q, want %q", c.step, got, c.want)
		}
	}
	if got, ok := stepHistoryText(dockerfile.OnbuildStep{Trigger: "COPY x /x"}, "/", nil); !ok || got != "ONBUILD COPY x /x" {
		t.Errorf("ONBUILD: %q %v, want an entry (ctrsp only, KD-019)", got, ok)
	}
}

func TestHistoryMarksFiredOnbuildTriggers(t *testing.T) {
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "x"), []byte("xx"), 0o644)
	img, _ := buildLayout(t, ctx, "FROM scratch AS b\nONBUILD COPY x /x\nONBUILD ENV T=1\nFROM b\nENV A=1\n")
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range cf.History {
		got = append(got, h.CreatedBy+" | "+h.Comment)
	}
	want := []string{
		"ONBUILD COPY x /x | " + historyTool() + ": trigger stored, runs in images built on this one",
		"ONBUILD ENV T=1 | " + historyTool() + ": trigger stored, runs in images built on this one",
		"COPY x /x | " + historyTool() + ": 1 file, 2 bytes; from ONBUILD of the base",
		"ENV T=1 | " + historyTool() + ": from ONBUILD of the base",
		"ENV A=1 | " + historyTool(),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("history:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
