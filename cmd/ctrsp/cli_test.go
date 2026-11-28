package main

import (
	"archive/tar"
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"containersplice.org/containersplice/internal/dockerfile"
)

// Tests for the command-line shape of D-073: version, per-command help,
// positional context, --file, -f -, --push as a boolean, --onbuild, check
// refusing build flags, --pull/--no-cache accepted, --secret/--ssh/--build-context refused.

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// cliCtx is a context directory with a.txt and a Dockerfile copying it.
func cliCtx(t *testing.T) (ctx, df string) {
	t.Helper()
	ctx = t.TempDir()
	if err := os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	df = filepath.Join(ctx, "Dockerfile")
	if err := os.WriteFile(df, []byte("FROM scratch\nCOPY a.txt /a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ctx, df
}

func TestVersion(t *testing.T) {
	for _, a := range []string{"version", "--version"} {
		code, out, errs := runCLI(a)
		if code != 0 || !strings.HasPrefix(out, "ctrsp ") || !strings.Contains(out, "\ngo: go") || !strings.Contains(out, "go-containerregistry: ") {
			t.Errorf("%s: exit %d out %q err %q", a, code, out, errs)
		}
	}
	if code, _, errs := runCLI("version", "x"); code != 2 || !strings.Contains(errs, "unexpected argument") {
		t.Errorf("version x: exit %d %q", code, errs)
	}
}

func TestPerCommandHelp(t *testing.T) {
	for _, args := range [][]string{{"build", "-h"}, {"build", "--help"}, {"help", "build"}} {
		code, out, _ := runCLI(args...)
		if code != 0 || !strings.Contains(out, "usage: ctrsp build") || !strings.Contains(out, "--layout DIR") {
			t.Errorf("%v: exit %d %q", args, code, out)
		}
		if strings.Contains(out, "--inspect-base ") || strings.Contains(out, "--ignore-onbuild") {
			t.Errorf("%v: hidden compatibility flags are listed: %q", args, out)
		}
	}
	for _, args := range [][]string{{"check", "-h"}, {"help", "check"}} {
		code, out, _ := runCLI(args...)
		if code != 0 || !strings.Contains(out, "usage: ctrsp check") || strings.Contains(out, "--layout") {
			t.Errorf("%v: exit %d %q", args, code, out)
		}
	}
	if code, out, _ := runCLI("help"); code != 0 || !strings.Contains(out, "version") || strings.Contains(out, "--layout") {
		t.Errorf("help: exit %d %q", code, out)
	}
	if code, _, errs := runCLI("build", "--zzz"); code != 2 || !strings.Contains(errs, "ctrsp build -h") {
		t.Errorf("bad flag: exit %d %q", code, errs)
	}
}

func TestPositionalContext(t *testing.T) {
	ctx, df := cliCtx(t)
	lay := func() string { return filepath.Join(t.TempDir(), "o") }
	// the Dockerfile elsewhere: the context must come from the argument, not -f's directory
	other := filepath.Join(t.TempDir(), "Dockerfile")
	os.WriteFile(other, []byte("FROM scratch\nCOPY a.txt /a\n"), 0o644)
	var digests []string
	for _, args := range [][]string{
		{"build", "-f", df, "--layout", lay()},                    // default: the Dockerfile's directory
		{"build", "-f", other, "--layout", lay(), ctx},            // flags first, as docker build
		{"build", ctx, "--file", other, "--layout", lay()},        // flags after the context
		{"build", "-f", other, "-C", ctx, "--layout", lay()},      // -C
		{"build", "-f", other, "-C", ctx, "--layout", lay(), ctx}, // -C and the same CONTEXT
		{"build", "-f", other, "--layout", lay(), "--", ctx},      // after --
	} {
		code, out, errs := runCLI(args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errs)
		}
		digests = append(digests, strings.TrimSpace(out))
	}
	for _, d := range digests[1:] {
		if d != digests[0] {
			t.Errorf("same build, different digests: %v", digests)
		}
	}
	bad := map[string][]string{
		"give one CONTEXT":   {"build", "-f", other, "--layout", lay(), ctx, ctx},
		"disagree":           {"build", "-f", other, "-C", t.TempDir(), "--layout", lay(), ctx},
		"is not a directory": {"build", "-f", other, "--layout", lay(), filepath.Join(ctx, "nope")},
	}
	for want, args := range bad {
		if code, _, errs := runCLI(args...); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%v: exit %d %q (want %q)", args, code, errs, want)
		}
	}
}

func TestDockerfileFromStdin(t *testing.T) {
	ctx, _ := cliCtx(t)
	// a context .dockerignore applies; an ignored source is then missing
	os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte("b.txt\n"), 0o644)
	os.WriteFile(filepath.Join(ctx, "b.txt"), []byte("b\n"), 0o644)
	old := stdin
	defer func() { stdin = old }()

	stdin = strings.NewReader("FROM scratch\nCOPY a.txt /a\n")
	code, out, errs := runCLI("build", "-f", "-", "--layout", filepath.Join(t.TempDir(), "o"), ctx)
	if code != 0 || !strings.HasPrefix(out, "sha256:") {
		t.Fatalf("exit %d out %q: %s", code, out, errs)
	}
	stdin = strings.NewReader("FROM scratch\nCOPY b.txt /b\n")
	if code, _, errs := runCLI("build", "-f", "-", "--layout", filepath.Join(t.TempDir(), "o"), ctx); code != 1 || !strings.Contains(errs, "b.txt") {
		t.Errorf("ignored file copied from a stdin Dockerfile: exit %d %s", code, errs)
	}
	stdin = strings.NewReader("FROM scratch\nRUN x\n")
	if code, _, errs := runCLI("check", "-f", "-"); code != 1 || !strings.Contains(errs, "stdin:2") {
		t.Errorf("check -f -: exit %d %s", code, errs)
	}
	stdin = strings.NewReader("FROM scratch\n")
	if code, _, errs := runCLI("build", "-f", "-", "--layout", filepath.Join(t.TempDir(), "o")); code != 2 || !strings.Contains(errs, "give the CONTEXT") {
		t.Errorf("build -f - without context: exit %d %s", code, errs)
	}
	ig, p, err := dockerfile.LoadIgnore(ctx, "")
	if err != nil || p != filepath.Join(ctx, ".dockerignore") || !ig.Active() {
		t.Errorf("LoadIgnore without a Dockerfile path: %v %q", err, p)
	}
}

func TestCheckRefusesBuildFlags(t *testing.T) {
	_, df := cliCtx(t)
	for _, extra := range [][]string{
		{"-C", "."}, {"--layout", "x"}, {"--push"}, {"--push=r/x"}, {"-t", "r/x"}, {"--quiet"}, {"--label", "a=b"},
		{"--onbuild", "ignore"}, {"--pull"}, {"--no-cache"}, {"--no-inspect-base"}, {"--inspect-base"}, {"-o", "type=tar,dest=x"},
	} {
		code, _, errs := runCLI(append([]string{"check", "-f", df}, extra...)...)
		if code != 2 || !strings.Contains(errs, extra[0]+" is a build flag") && !strings.Contains(errs, strings.SplitN(extra[0], "=", 2)[0]+" is a build flag") {
			t.Errorf("check %v: exit %d %q", extra, code, errs)
		}
	}
	if code, _, errs := runCLI("check", "-f", df, "."); code != 2 || !strings.Contains(errs, "check takes no context") {
		t.Errorf("check with a context: exit %d %q", code, errs)
	}
	// the common flags stay
	if code, _, errs := runCLI("check", "--file", df, "--strict", "--target", "x", "--platform", "linux/amd64", "--build-arg", "A=1"); code != 2 || !strings.Contains(errs, "--target") {
		t.Errorf("check with common flags: exit %d %q", code, errs)
	}
}

func TestRefusedAndAcceptedDockerFlags(t *testing.T) {
	_, df := cliCtx(t)
	for _, f := range []string{"--secret=id=x", "--ssh=default"} {
		code, _, errs := runCLI("build", "-f", df, "--layout", filepath.Join(t.TempDir(), "o"), f)
		if code != 2 || !strings.Contains(errs, "is not supported") {
			t.Errorf("%s: exit %d %q", f, code, errs)
		}
	}
	code, out, errs := runCLI("build", "-f", df, "--layout", filepath.Join(t.TempDir(), "o"), "--pull", "--no-cache")
	_, out2, _ := runCLI("build", "-f", df, "--layout", filepath.Join(t.TempDir(), "o"))
	if code != 0 || out != out2 {
		t.Errorf("--pull --no-cache must change nothing: exit %d %q vs %q: %s", code, out, out2, errs)
	}
}

func TestOnbuildFlagValues(t *testing.T) {
	_, df := cliCtx(t)
	lay := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "-f", df, "--layout", lay, "--onbuild", "some"); code != 2 || !strings.Contains(errs, "want apply, env or ignore") {
		t.Errorf("bad --onbuild: exit %d %q", code, errs)
	}
	if code, _, errs := runCLI("build", "-f", df, "--layout", lay, "--onbuild=env", "--ignore-onbuild"); code != 2 || !strings.Contains(errs, "exclude each other") {
		t.Errorf("--onbuild with an old flag: exit %d %q", code, errs)
	}
	if code, _, errs := runCLI("build", "-f", df, "--layout", lay, "--onbuild=apply"); code != 0 {
		t.Errorf("--onbuild=apply: exit %d %q", code, errs)
	}
}

func TestPushIsBooleanAsBuildx(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	ctx, df := cliCtx(t)

	// -t a -t b --push CONTEXT: both names pushed, same digest printed
	code, out, errs := runCLI("build", "-t", host+"/app:a", "-t", host+"/app:b", "--push", "--insecure", "-f", df, ctx)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	want := strings.TrimSpace(out)
	for _, tag := range []string{"a", "b"} {
		ref, _ := name.ParseReference(host + "/app:" + tag)
		d, err := remote.Head(ref)
		if err != nil || d.Digest.String() != want {
			t.Errorf("%s: %v %v want %s", tag, d, err, want)
		}
	}
	// --push=REF still names the destination
	if code, out, errs := runCLI("build", "--push="+host+"/app:c", "--insecure", "-f", df); code != 0 || strings.TrimSpace(out) != want {
		t.Errorf("--push=REF: exit %d %q %s", code, out, errs)
	}
	// the old space form: the REF becomes a CONTEXT, so it fails with a hint
	for _, args := range [][]string{
		{"build", "-f", df, "--push", host + "/app:d", "--insecure"},
		{"build", "-f", df, "--push", host + "/app:d", "--insecure", ctx},
		{"build", "-f", df, "--push", "--insecure"},
	} {
		if code, _, errs := runCLI(args...); code != 2 || !strings.Contains(errs, "--push takes no value") {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
	// --push=false is no output
	if code, _, errs := runCLI("build", "-f", df, "-t", host+"/app:e", "--push=false"); code != 2 || !strings.Contains(errs, "give exactly one") {
		t.Errorf("--push=false: exit %d %q", code, errs)
	}
}

// Reviewer finding 1 on PR #135: with a CONTEXT (or -C) and no -f, the
// Dockerfile is CONTEXT/Dockerfile, not ./Dockerfile, as docker build.
func TestContextWithoutFileUsesContextDockerfile(t *testing.T) {
	ctx, _ := cliCtx(t)
	cwd := t.TempDir()
	// a different Dockerfile in the working directory must not be used
	os.WriteFile(filepath.Join(cwd, "Dockerfile"), []byte("FROM scratch\nLABEL wrong=yes\n"), 0o644)
	t.Chdir(cwd)
	_, want, _ := runCLI("build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", filepath.Join(t.TempDir(), "o"), ctx)
	for _, args := range [][]string{
		{"build", "--layout", filepath.Join(t.TempDir(), "o"), ctx},
		{"build", "-C", ctx, "--layout", filepath.Join(t.TempDir(), "o")},
	} {
		code, out, errs := runCLI(args...)
		if code != 0 || out != want {
			t.Errorf("%v: exit %d %q want %q: %s", args, code, out, want, errs)
		}
	}
	// without a context, ./Dockerfile and its directory as before
	_, wrong, _ := runCLI("build", "--layout", filepath.Join(t.TempDir(), "o"))
	if wrong == want || wrong == "" {
		t.Errorf("no context: got %q", wrong)
	}
}

// Reviewer findings 2, 3 and 7 on PR #135.
func TestPushValuesAndHints(t *testing.T) {
	ctx, df := cliCtx(t)
	lay := filepath.Join(t.TempDir(), "o")
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"build", "-f", df, "-C", ctx, "--push", "r.example/app:1"}, "--push takes no value"}, // the old script form
		{[]string{"build", "-f", df, "--push=0", "-t", "r.example/app:1"}, "give exactly one"},         // 0 is false, not a ref
		{[]string{"build", "-f", df, "--push=1"}, "--push needs a -t REF"},                             // 1 is true
		{[]string{"build", "-f", df, "--push=", "-t", "r.example/app:1"}, "--push= needs a value"},
		{[]string{"build", "-f", df, "--layout", lay, "-"}, "context from stdin"},
	}
	for _, c := range cases {
		if code, _, errs := runCLI(c.args...); code != 2 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: exit %d %q (want %q)", c.args, code, errs, c.want)
		}
	}
}

// D-074: -q, --progress, --load, -o type=registry.
func TestProgressQuietAndLoad(t *testing.T) {
	_, df := cliCtx(t)
	lay := func() string { return filepath.Join(t.TempDir(), "o") }
	_, want, _ := runCLI("build", "-f", df, "--layout", lay())
	for _, extra := range [][]string{{"-q"}, {"--progress=plain"}, {"--progress", "auto"}, {"--progress=quiet"}, {"--progress=auto", "-q", "--pull", "--no-cache"}} {
		code, out, errs := runCLI(append([]string{"build", "-f", df, "--layout", lay()}, extra...)...)
		if code != 0 || out != want {
			t.Errorf("%v: exit %d %q want %q: %s", extra, code, out, want, errs)
		}
	}
	for want, extra := range map[string][]string{
		"want auto, plain":                   {"--progress=fancy"},
		"cannot be used together":            {"--progress=plain", "-q"}, // as buildx (probe T14, 2026-11-18)
		"--progress=tty and -q/--quiet":      {"--quiet", "--progress=tty"},
		"--load is not supported: ctrsp has": {"--load"},
		"no daemon":                          {"--load=true"},
	} {
		if code, _, errs := runCLI(append([]string{"build", "-f", df, "--layout", lay()}, extra...)...); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%v: exit %d %q (want %q)", extra, code, errs, want)
		}
	}
	for _, f := range []string{"-q", "--progress=plain"} {
		if code, _, errs := runCLI("check", "-f", df, f); code != 2 || !strings.Contains(errs, "is a build flag") {
			t.Errorf("check %s: exit %d %q", f, code, errs)
		}
	}
}

func TestOutputTypeRegistry(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	ctx, df := cliCtx(t)
	head := func(ref string) string {
		r, _ := name.ParseReference(ref)
		d, err := remote.Head(r)
		if err != nil {
			return ""
		}
		return d.Digest.String()
	}
	// with -t names, as --push
	code, out, errs := runCLI("build", "-t", host+"/app:r1", "-o", "type=registry", "--insecure", ctx)
	want := strings.TrimSpace(out)
	if code != 0 || head(host+"/app:r1") != want {
		t.Fatalf("type=registry with -t: exit %d %q: %s", code, out, errs)
	}
	// with name=, as --push=REF
	code, out, errs = runCLI("build", "--output=type=registry,name="+host+"/app:r2", "--insecure", ctx)
	if code != 0 || strings.TrimSpace(out) != want || head(host+"/app:r2") != want {
		t.Errorf("type=registry,name=: exit %d %q: %s", code, out, errs)
	}
	for want, args := range map[string][]string{
		"the same output":                   {"build", "-f", df, "-t", host + "/app:x", "--push", "-o", "type=registry"},
		"-o type=registry needs a -t REF":   {"build", "-f", df, "-o", "type=registry"},
		"not dest=":                         {"build", "-f", df, "-o", "type=registry,dest=x"},
		"only supported with type":          {"build", "-f", df, "-o", "type=tar,dest=x,name=a/b"},
		"name=\"Bad Ref\"":                  {"build", "-f", df, "-o", "type=registry,name=Bad Ref"},
		"two outputs":                       {"build", "-f", df, "-o", "type=registry,name=" + host + "/app:y", "--layout", t.TempDir()},
		"two outputs; give exactly one":     {"build", "-f", df, "-o", "type=registry", "--layout", t.TempDir()}, // no -t: still about outputs
		"name= needs a value":               {"build", "-f", df, "-t", host + "/app:z", "-o", "type=registry,name="},
		"pushes only the -t names":          {"build", "-f", df, "-o", "type=registry,name=" + host + "/app:n", "-t", host + "/app:t"},
		"or -o type=registry":               {"build", "-f", df},
		"--push takes no value since D-073": {"build", "-f", df, "-o", "type=tar,dest=x", "--push", host + "/app:old", ctx}, // hint kept with other -o
	} {
		if code, _, errs := runCLI(args...); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%v: exit %d %q (want %q)", args, code, errs, want)
		}
	}
}

// D-077: docker build flags that ctrsp accepts with no effect, --check, and
// the attestation flags.
func TestNoEffectFlags(t *testing.T) {
	ctx, df := cliCtx(t)
	lay := func() string { return filepath.Join(t.TempDir(), "o") }
	_, want, _ := runCLI("build", "-f", df, "--layout", lay())
	cases := []struct {
		extra []string
		note  string // "" = no note expected
	}{
		{[]string{"--provenance=false", "--sbom=false"}, ""},
		{[]string{"--provenance=0", "--sbom=f"}, ""},
		{[]string{"--rm", "--force-rm", "--compress", "--no-cache-filter", "a"}, ""},
		{[]string{"--network=none", "--add-host", "h:10.0.0.1", "--cache-to", "type=inline", "--builder", "b"},
			"no effect in ctrsp: --add-host (no RUN), --builder (no builders), --cache-to (no build cache, nothing is exported), --network (no RUN)"},
		{[]string{"--shm-size", "1g", "--ulimit", "nofile=1024", "--cgroup-parent", "x", "--security-opt", "seccomp=unconfined", "--allow", "network.host", "--cache-from", "type=registry,ref=r/x"},
			"--allow (no RUN), --cache-from (no build cache), --cgroup-parent (no RUN), --security-opt (no RUN), --shm-size (no RUN), --ulimit (no RUN)"},
	}
	for _, c := range cases {
		code, out, errs := runCLI(append([]string{"build", "-f", df, "--layout", lay(), ctx}, c.extra...)...)
		if code != 0 || out != want {
			t.Errorf("%v: exit %d %q want %q: %s", c.extra, code, out, want, errs)
			continue
		}
		if got := strings.Contains(errs, "no effect in ctrsp"); got != (c.note != "") || !strings.Contains(errs, c.note) {
			t.Errorf("%v: note %q, want %q", c.extra, errs, c.note)
		}
		if c.note != "" { // -q hides it
			if _, _, errs := runCLI(append([]string{"build", "-q", "-f", df, "--layout", lay(), ctx}, c.extra...)...); strings.Contains(errs, "no effect") {
				t.Errorf("%v -q: note shown: %q", c.extra, errs)
			}
		}
	}
	for want, extra := range map[string][]string{
		"--sbom=true is not supported":        {"--sbom=true"},
		"--attest is not supported":           {"--attest", "type=sbom"},
		"--call \"outline\" is not supported": {"--call=outline"},
		"write --provenance=false":            {"--provenance", "false"},
		"contradict each other":               {"--check", "--call=build"},
	} {
		if code, _, errs := runCLI(append([]string{"build", "-f", df, "--layout", lay()}, extra...)...); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%v: exit %d %q (want %q)", extra, code, errs, want)
		}
	}
	for _, f := range []string{"--network=none", "--check", "--provenance=false", "--rm"} {
		if code, _, errs := runCLI("check", "-f", df, f); code != 2 || !strings.Contains(errs, "is a build flag") {
			t.Errorf("check %s: exit %d %q", f, code, errs)
		}
	}
}

func TestBuildCheck(t *testing.T) {
	ctx, _ := cliCtx(t)
	for _, f := range []string{"--check", "--call=check"} {
		lay := filepath.Join(t.TempDir(), "o")
		code, out, errs := runCLI("build", f, "-t", "r.example/app:1", "--layout", lay, ctx)
		if code != 0 || !strings.Contains(out, "OK (1 stage(s), 1 step(s))") || !strings.Contains(errs, "--check builds nothing; ignored: --layout, -t") {
			t.Errorf("%s: exit %d %q %q", f, code, out, errs)
		}
		if _, err := os.Stat(lay); err == nil {
			t.Errorf("%s: an output was written", f)
		}
		if code, out, _ := runCLI("build", f, ctx); code != 0 || !strings.Contains(out, "OK") { // no output needed
			t.Errorf("%s without an output: exit %d %q", f, code, out)
		}
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, "Dockerfile"), []byte("FROM scratch\nRUN x\n"), 0o644)
	if code, _, errs := runCLI("build", "--check", bad); code != 1 || !strings.Contains(errs, "RUN is not supported") {
		t.Errorf("--check with RUN: exit %d %q", code, errs)
	}
	if code, out, errs := runCLI("build", "--call=build", "--layout", filepath.Join(t.TempDir(), "o"), ctx); code != 0 || !strings.HasPrefix(out, "sha256:") {
		t.Errorf("--call=build: exit %d %q %s", code, out, errs)
	}
}

// D-082: filesystem exports and --annotation.
func TestFilesystemExports(t *testing.T) {
	ctx, df := cliCtx(t)
	dir := filepath.Join(t.TempDir(), "fs")
	code, out, errs := runCLI("build", "-f", df, "-o", "type=local,dest="+dir, "-t", "r.example/a:1", ctx)
	if code != 0 || !strings.HasPrefix(out, "sha256:") || !strings.Contains(errs, "the -t names are not used") {
		t.Fatalf("type=local: exit %d %q %s", code, out, errs)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(b) != "hello\n" {
		t.Errorf("local export: %q %v", b, err)
	}
	meta := filepath.Join(t.TempDir(), "m.json")
	if code, _, errs := runCLI("build", "-f", df, "-o", "type=local,dest="+filepath.Join(t.TempDir(), "x"), "-t", "r.example/a:1", "--metadata-file", meta, ctx); code != 0 {
		t.Fatalf("metadata: exit %d %s", code, errs)
	}
	if b, _ := os.ReadFile(meta); strings.Contains(string(b), "image.name") {
		t.Errorf("metadata of a filesystem export names images: %s", b)
	}
	tf := filepath.Join(t.TempDir(), "fs.tar")
	if code, _, errs := runCLI("build", "-f", df, "-o", "type=tar,dest="+tf, ctx); code != 0 {
		t.Fatalf("type=tar: exit %d %s", code, errs)
	}
	f, _ := os.Open(tf)
	defer f.Close()
	tr := tar.NewReader(f)
	h, err := tr.Next()
	if err != nil || h.Name != "a" {
		t.Errorf("filesystem tar: first entry %v %v (want a, not manifest.json)", h, err)
	}
	// several platforms: one directory per platform, as buildx
	md := filepath.Join(t.TempDir(), "mp")
	if code, _, errs := runCLI("build", "-f", df, "--platform", "linux/amd64,linux/arm64/v8", "-o", "type=local,dest="+md, ctx); code != 0 {
		t.Fatalf("multi-platform local: exit %d %s", code, errs)
	}
	for _, p := range []string{"linux_amd64", "linux_arm64_v8"} {
		if _, err := os.Stat(filepath.Join(md, p, "a")); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestAnnotations(t *testing.T) {
	ctx, df := cliCtx(t)
	lay := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "-f", df, "--layout", lay, "--annotation", "org.example.a=1", "--annotation", "manifest:org.example.b=x=y", ctx); code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	m, err := layoutImage(t, lay).Manifest()
	if err != nil || m.Annotations["org.example.a"] != "1" || m.Annotations["org.example.b"] != "x=y" {
		t.Errorf("manifest annotations %v %v", m.Annotations, err)
	}
	// index annotations need several platforms
	lay2 := filepath.Join(t.TempDir(), "o")
	if code, _, errs := runCLI("build", "-f", df, "--platform", "linux/amd64,linux/arm64", "--layout", lay2,
		"--annotation", "index:org.example.i=yes", "--annotation", "manifest,index:org.example.both=1", ctx); code != 0 {
		t.Fatalf("multi-platform: exit %d %s", code, errs)
	}
	p, _ := layout.FromPath(lay2)
	outer, _ := p.ImageIndex()
	om, _ := outer.IndexManifest()
	idx, err := outer.ImageIndex(om.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	im, _ := idx.IndexManifest()
	if im.Annotations["org.example.i"] != "yes" || im.Annotations["org.example.both"] != "1" {
		t.Errorf("index annotations %v", im.Annotations)
	}
	child, _ := idx.Image(im.Manifests[0].Digest)
	cm, _ := child.Manifest()
	if cm.Annotations["org.example.both"] != "1" || cm.Annotations["org.example.i"] != "" {
		t.Errorf("child manifest annotations %v", cm.Annotations)
	}
	for want, a := range map[string]string{
		"want [manifest|index:]KEY=VALUE":     "novalue",
		"empty key":                           "manifest:=x",
		"type \"manifest-descriptor\" is not": "manifest-descriptor:k=v",
		"type \"manifest[linux/amd64]\" is":   "manifest[linux/amd64]:k=v",
	} {
		if code, _, errs := runCLI("build", "-f", df, "--layout", filepath.Join(t.TempDir(), "o"), "--annotation", a, ctx); code != 2 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d %q (want %q)", a, code, errs, want)
		}
	}
	if code, _, errs := runCLI("build", "-f", df, "--layout", filepath.Join(t.TempDir(), "o"), "--annotation", "index:k=v", ctx); code != 2 || !strings.Contains(errs, "needs an image index") {
		t.Errorf("index on one platform: exit %d %q", code, errs)
	}
	for _, o := range []string{"type=docker,dest=x.tar", "type=local,dest=x", "type=tar,dest=x.tar"} {
		if code, _, errs := runCLI("build", "-f", df, "-o", o, "--annotation", "k=v", ctx); code != 2 || !strings.Contains(errs, "needs an OCI image output") {
			t.Errorf("--annotation with -o %s: exit %d %q", o, code, errs)
		}
	}
}
