package dockerfile

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func td(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "dockerfile", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parse(t *testing.T, src string, opt Options) (*Plan, error) {
	t.Helper()
	return ParseWithOptions(strings.NewReader(src), opt)
}

func TestErrors(t *testing.T) {
	tests := []struct {
		file  string
		opt   Options
		class Class
		line  int
		col   int
		msg   string // substring of Msg
		hint  string // substring of Hint
	}{
		{"run-simple.Dockerfile", Options{File: "x.Dockerfile"}, ClassRun, 3, 5, "RUN is not supported", "golden base image"},
		{"run-heredoc.Dockerfile", Options{}, ClassRun, 2, 1, "heredoc", "never executes code"},
		{"run-mount.Dockerfile", Options{}, ClassRun, 2, 1, "--mount", "real builder"},
		{"run-exec.Dockerfile", Options{}, ClassRun, 2, 1, "RUN is not supported", "digest"},
		{"unknown-instruction.Dockerfile", Options{}, ClassRejected, 2, 1, "FROBNICATE", "docs/language.md"},
		{"bad-flag.Dockerfile", Options{}, ClassSyntax, 2, 1, "bogus", ""},
		{"missing-dest.Dockerfile", Options{}, ClassSyntax, 2, 1, "", ""},
		{"no-from.Dockerfile", Options{}, ClassSemantic, 1, 1, "before any FROM", ""},
		{"add-url.Dockerfile", Options{}, ClassPlanned, 2, 1, "remote source", "COPY"},
		{"copy-from-image.Dockerfile", Options{}, "", 0, 0, "", ""}, // Supported since D-090
		{"bad-stage-ref.Dockerfile", Options{}, ClassSemantic, 2, 1, "defined after this stage", "earlier stage"},
		{"empty-from-var.Dockerfile", Options{}, ClassSemantic, 1, 1, "empty", "ARG"},
		{"basic.Dockerfile", Options{Strict: false, BuildArgs: nil}, "", 0, 0, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			_, err := parse(t, td(t, tc.file), tc.opt)
			if tc.class == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ce *ClassifiedError
			if !errors.As(err, &ce) {
				t.Fatalf("want ClassifiedError, got %v", err)
			}
			if ce.Class != tc.class || ce.Line != tc.line || ce.Col != tc.col {
				t.Errorf("got class=%s line=%d col=%d (%v), want %s %d %d", ce.Class, ce.Line, ce.Col, ce, tc.class, tc.line, tc.col)
			}
			if !strings.Contains(ce.Msg, tc.msg) || !strings.Contains(ce.Hint, tc.hint) {
				t.Errorf("msg/hint mismatch: %q / %q", ce.Msg, ce.Hint)
			}
			want := tc.opt.File
			if want == "" {
				want = "Dockerfile"
			}
			if !strings.HasPrefix(err.Error(), want+":") {
				t.Errorf("error should start with file name %q: %s", want, err)
			}
		})
	}
}

func TestRunMessageNamesFileLineAndWhy(t *testing.T) {
	_, err := parse(t, td(t, "run-simple.Dockerfile"), Options{File: "app/Dockerfile"})
	s := err.Error()
	for _, want := range []string{"app/Dockerfile:3:5", "never executes code", "golden base image", "docker buildx"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestMultipleErrorsReported(t *testing.T) {
	_, err := parse(t, "FROM scratch\nRUN a\nFOO b\nRUN c\n", Options{})
	var l ErrorList
	if !errors.As(err, &l) || len(l) != 3 {
		t.Fatalf("want 3 errors, got %v", err)
	}
}

func TestBasic(t *testing.T) {
	p, err := parse(t, td(t, "basic.Dockerfile"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Syntax != "docker/dockerfile:1" || len(p.MetaArgs) != 2 || len(p.Stages) != 1 {
		t.Fatalf("plan: %+v", p)
	}
	st := p.Stages[0]
	if st.Name != "app" || st.Platform != "linux/amd64" ||
		st.Base != "registry.example/golden/base@sha256:0000000000000000000000000000000000000000000000000000000000000000" {
		t.Errorf("stage: %+v", st)
	}
	var kinds []string
	for _, s := range st.Steps {
		kinds = append(kinds, s.Kind())
	}
	want := "ARG ENV LABEL WORKDIR USER COPY EXPOSE VOLUME STOPSIGNAL SHELL HEALTHCHECK ENTRYPOINT CMD ONBUILD MAINTAINER"
	if strings.Join(kinds, " ") != want {
		t.Errorf("kinds = %v", kinds)
	}
	env := st.Steps[1].(EnvStep)
	if !reflect.DeepEqual(env.Vars, []KV{{"APP_HOME", "/opt/app"}, {"APP_VERSION", "1.2.3"}}) {
		t.Errorf("env %v", env.Vars)
	}
	if got := st.Steps[2].(LabelStep).Labels[0]; got != (KV{"org.opencontainers.image.version", "1.2.3"}) {
		t.Errorf("label %v", got)
	}
	if st.Steps[3].(WorkdirStep).Path != "/opt/app" {
		t.Errorf("workdir")
	}
	cp := st.Steps[5].(CopyStep)
	if cp.Chown != "1000:1000" || cp.Chmod != "0644" || !cp.Link || cp.Dest != "/opt/app/" ||
		!reflect.DeepEqual(cp.Sources, []string{"app.conf", "conf/"}) || cp.FromStage != -1 {
		t.Errorf("copy %+v", cp)
	}
	if !reflect.DeepEqual(st.Steps[6].(ExposeStep).Ports, []string{"53/udp", "8080"}) {
		t.Errorf("expose %v", st.Steps[6])
	}
	if !reflect.DeepEqual(st.Steps[7].(VolumeStep).Paths, []string{"/data", "/cache"}) {
		t.Errorf("volume")
	}
	hc := st.Steps[10].(HealthcheckStep)
	if hc.Interval != 30*time.Second || hc.Timeout != 3*time.Second || hc.Retries != 2 || hc.Test[0] != "CMD-SHELL" {
		t.Errorf("healthcheck %+v", hc)
	}
	if e := st.Steps[11].(EntrypointStep); e.Shell || e.Cmd[0] != "/opt/app/bin/server" {
		t.Errorf("entrypoint %+v", e)
	}
	if st.Steps[13].(OnbuildStep).Trigger != "COPY . /src" {
		t.Errorf("onbuild %q", st.Steps[13].(OnbuildStep).Trigger)
	}
	if st.Steps[5].Position().Line != 10 || st.Steps[5].Position().Col != 1 {
		t.Errorf("pos %+v", st.Steps[5].Position())
	}
	if len(p.Warnings) < 2 { // syntax directive + MAINTAINER
		t.Errorf("warnings %v", p.Warnings)
	}
}

func TestARGExpansion(t *testing.T) {
	src := `ARG V=1
ARG IMG=alpine
FROM ${IMG}:${V} AS a
ARG V
ARG W=${V}-w
ARG NOVAL
ENV V=fromenv
WORKDIR /$V/$W/${NOVAL:-dflt}
FROM a
WORKDIR /${V:-unset}
`
	tests := []struct {
		name  string
		args  map[string]string
		base  string
		wd1   string
		wd2   string
		unuse []string
	}{
		{"defaults", nil, "alpine:1", "/fromenv/1-w/dflt", "/unset", nil},
		{"override meta", map[string]string{"V": "9", "IMG": "busybox"}, "busybox:9", "/fromenv/9-w/dflt", "/unset", nil},
		{"build arg inside stage", map[string]string{"NOVAL": "x", "ZZ": "1"}, "alpine:1", "/fromenv/1-w/x", "/unset", []string{"ZZ"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := parse(t, src, Options{BuildArgs: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if p.Stages[0].Base != tc.base {
				t.Errorf("base %q", p.Stages[0].Base)
			}
			steps := p.Stages[0].Steps
			if got := steps[len(steps)-1].(WorkdirStep).Path; got != tc.wd1 {
				t.Errorf("wd1 %q want %q", got, tc.wd1)
			}
			// stage "a" is the base of stage 1: ENV V is inherited, ARG is not
			if p.Stages[1].BaseStage != 0 {
				t.Errorf("BaseStage %d", p.Stages[1].BaseStage)
			}
			if got := p.Stages[1].Steps[0].(WorkdirStep).Path; got != "/fromenv" {
				t.Errorf("inherited env: wd2 %q", got)
			}
			if !reflect.DeepEqual(p.UnusedArgs, tc.unuse) {
				t.Errorf("unused %v want %v", p.UnusedArgs, tc.unuse)
			}
		})
	}
	// ARG without default inherits the global value; ARG W default expanded.
	p, _ := parse(t, src, Options{})
	a := p.Stages[0].Steps[0].(ArgStep)
	if a.Name != "V" || a.Default != nil || a.Value == nil || *a.Value != "1" {
		t.Errorf("ARG V inherit: %+v", a)
	}
}

func TestPredefinedPlatformArgs(t *testing.T) {
	p, err := parse(t, "FROM --platform=$BUILDPLATFORM alpine AS b\nARG TARGETARCH\nENV A=$TARGETARCH\n", Options{Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Stages[0].Platform != "linux/arm64" || p.Stages[0].Steps[1].(EnvStep).Vars[0].Value != "arm64" {
		t.Errorf("%+v", p.Stages[0])
	}
}

func TestUndefinedVariableWarns(t *testing.T) {
	p, err := parse(t, "FROM scratch\nWORKDIR /$NOPE\n", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0].Msg, "$NOPE") || p.Warnings[0].Pos.Line != 2 {
		t.Errorf("warnings %v", p.Warnings)
	}
}

func TestMultistage(t *testing.T) {
	p, err := parse(t, td(t, "multistage.Dockerfile"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Stages) != 3 || !p.Stages[1].Scratch || p.Stages[2].BaseStage != 1 || p.Stages[2].Base != "rootfs" {
		t.Fatalf("%+v", p.Stages)
	}
	c0 := p.Stages[1].Steps[0].(CopyStep)
	c1 := p.Stages[1].Steps[1].(CopyStep)
	if c0.FromStage != 0 || c1.FromStage != 0 || !c1.Parents {
		t.Errorf("%+v %+v", c0, c1)
	}
	// ENV is inherited through the stage chain
	if p.Stages[2].Steps[0].Kind() != "ENV" {
		t.Errorf("steps %v", p.Stages[2].Steps)
	}
}

func TestHeredocCopy(t *testing.T) {
	p, err := parse(t, td(t, "heredoc-copy.Dockerfile"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	st := p.Stages[0].Steps
	a, b := st[1].(CopyStep), st[2].(CopyStep)
	if a.Dest != "/etc/greeting" || len(a.Inline) != 1 || a.Inline[0].Data != "hello world\n" {
		t.Errorf("expanding heredoc: %+v", a)
	}
	if b.Inline[0].Data != "hello $NAME\n" {
		t.Errorf("quoted heredoc must not expand: %q", b.Inline[0].Data)
	}
}

func TestStrictRequiresDigest(t *testing.T) {
	src := "FROM alpine:3.20\nFROM scratch\nFROM alpine@sha256:" + strings.Repeat("a", 64) + "\n"
	if _, err := parse(t, src, Options{}); err != nil {
		t.Fatalf("non-strict: %v", err)
	}
	_, err := parse(t, src, Options{Strict: true})
	var l ErrorList
	if !errors.As(err, &l) || len(l) != 1 || l[0].Class != ClassPolicy || l[0].Line != 1 {
		t.Fatalf("strict: %v", err)
	}
}

func TestAllowPlanned(t *testing.T) {
	p, err := parse(t, td(t, "add-url.Dockerfile"), Options{AllowPlanned: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := p.Stages[0].Steps[0].(AddStep).Remote; len(r) != 1 {
		t.Errorf("remote %v", r)
	}
	if _, err := parse(t, td(t, "copy-from-image.Dockerfile"), Options{AllowPlanned: true}); err != nil {
		t.Error(err)
	}
}

func TestEscapeDirectiveAndContinuation(t *testing.T) {
	src := "# escape=`\nFROM scratch\nENV A=1 `\n    B=2\nWORKDIR C:\\x\n"
	p, err := parse(t, src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	env := p.Stages[0].Steps[0].(EnvStep)
	if len(env.Vars) != 2 || env.Position().Line != 3 || env.Position().EndLine != 4 || p.Escape != '`' {
		t.Errorf("%+v %q", env, p.Escape)
	}
}

func TestEmptyAndCRLF(t *testing.T) {
	if _, err := parse(t, "", Options{}); err == nil {
		t.Error("empty file must fail")
	}
	if _, err := parse(t, "# only a comment\n", Options{}); err == nil {
		t.Error("comment-only file must fail")
	}
	if _, err := parse(t, "FROM scratch\r\nUSER 1\r\n", Options{}); err != nil {
		t.Errorf("CRLF: %v", err)
	}
}

func TestParseDefault(t *testing.T) {
	if _, err := Parse(strings.NewReader("FROM scratch\n")); err != nil {
		t.Fatal(err)
	}
}
