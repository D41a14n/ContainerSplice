package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// hostLog records the host of every request and answers from next (nil: 204).
type hostLog struct {
	mu    sync.Mutex
	hosts []string
	body  [][]byte
	next  http.RoundTripper
}

func (h *hostLog) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.hosts = append(h.hosts, r.URL.Host)
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		h.body = append(h.body, b)
	}
	h.mu.Unlock()
	if h.next == nil {
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return h.next.RoundTrip(r)
}

func (h *hostLog) get() ([]string, [][]byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string{}, h.hosts...), h.body
}

// failReader fails the test if anything tries to read an answer.
type failReader struct{ t *testing.T }

func (f failReader) Read([]byte) (int, error) {
	f.t.Error("a question was asked")
	return 0, io.EOF
}

// telemetryEnv isolates the config dir and the hooks; it returns the sender log.
func telemetryEnv(t *testing.T, tty bool, in io.Reader) *hostLog {
	t.Helper()
	isolateConfigDir(t)
	t.Setenv("CTRSP_TELEMETRY", "")
	oi, oa, ow, oh, ob := interactive, answers, promptWait, telemetryHTTP, openBrowser
	t.Cleanup(func() { interactive, answers, promptWait, telemetryHTTP, openBrowser = oi, oa, ow, oh, ob })
	interactive = func() bool { return tty }
	answers = in
	promptWait = 200 * time.Millisecond
	openBrowser = func(string) {}
	l := &hostLog{}
	telemetryHTTP = &http.Client{Transport: l}
	return l
}

// isolateConfigDir points os.UserConfigDir at a fresh temporary directory on every platform: HOME (macOS and the
// Linux fallback), XDG_CONFIG_HOME (Linux) and APPDATA (Windows). Setting only HOME and XDG_CONFIG_HOME left Windows
// tests on the machine's real %AppData%.
func isolateConfigDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "cfg"))
	t.Setenv("APPDATA", filepath.Join(d, "cfg"))
	return d
}

func cfgFile(t *testing.T) string {
	p, err := telemetryConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func checkArgs() []string { return []string{"check", "-f", td("basic.Dockerfile")} }

func TestNoPromptNoSendWithoutTTY(t *testing.T) {
	l := telemetryEnv(t, false, nil)
	answers = failReader{t}
	saveConfig(telemetryConfig{Asked: true, Enabled: true, InstallID: "x"}) // even when on
	var out, errb strings.Builder
	if code := run(checkArgs(), &out, &errb); code != 0 {
		t.Fatal(errb.String())
	}
	if h, _ := l.get(); len(h) != 0 || strings.Contains(errb.String(), "[y/N]") {
		t.Errorf("sent %v / stderr %q", h, errb.String())
	}
}

func TestNoConfigWrittenWithoutTTY(t *testing.T) {
	telemetryEnv(t, false, nil)
	answers = failReader{t}
	var out, errb strings.Builder
	run(checkArgs(), &out, &errb)
	if _, err := os.Stat(cfgFile(t)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config written without a terminal: %v", err)
	}
}

func TestCIIsNotInteractive(t *testing.T) {
	for _, v := range ciVars {
		t.Setenv(v, "")
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	if isInteractive() || !inCI() {
		t.Error("CI must count as not interactive")
	}
}

func TestEnvOffDisablesAll(t *testing.T) {
	for _, v := range []string{"0", "false", "off"} {
		l := telemetryEnv(t, true, nil)
		answers = failReader{t}
		t.Setenv("CTRSP_TELEMETRY", v)
		saveConfig(telemetryConfig{Asked: true, Enabled: true, InstallID: "x"})
		var out, errb strings.Builder
		run(checkArgs(), &out, &errb)
		run([]string{"check", "-f", td("run-simple.Dockerfile")}, &out, &errb)
		if h, _ := l.get(); len(h) != 0 {
			t.Errorf("%s: sent %v", v, h)
		}
		if strings.Contains(errb.String(), "feedback --attach") {
			t.Errorf("%s: hint shown", v)
		}
		if code := run([]string{"feedback", "--attach", td("basic.Dockerfile")}, &out, &errb); code == 0 {
			t.Errorf("%s: feedback --attach must refuse", v)
		}
	}
}

func TestPromptTimeoutIsNo(t *testing.T) {
	pr, pw := io.Pipe() // never answered
	defer pw.Close()
	l := telemetryEnv(t, true, pr)
	var out, errb strings.Builder
	run(checkArgs(), &out, &errb)
	if !strings.Contains(errb.String(), "[y/N]") || !strings.Contains(errb.String(), "no answer") {
		t.Errorf("stderr %q", errb.String())
	}
	c := loadConfig()
	if !c.Asked || c.Enabled || c.InstallID != "" {
		t.Errorf("config %+v", c)
	}
	answers = failReader{t} // remembered: asked once only
	errb.Reset()
	run(checkArgs(), &out, &errb)
	if h, _ := l.get(); len(h) != 0 || strings.Contains(errb.String(), "[y/N]") {
		t.Errorf("sent %v / asked again %q", h, errb.String())
	}
}

func TestPromptNotOnStdinDockerfile(t *testing.T) {
	telemetryEnv(t, true, nil)
	answers = failReader{t}
	old := stdin
	defer func() { stdin = old }()
	stdin = strings.NewReader("FROM scratch\n")
	var out, errb strings.Builder
	run([]string{"check", "-f", "-"}, &out, &errb)
}

func TestYesSendsSkeletonOnly(t *testing.T) {
	l := telemetryEnv(t, true, strings.NewReader("y\n"))
	dir := t.TempDir()
	df := filepath.Join(dir, "Dockerfile.alice-secret")
	os.WriteFile(df, []byte("FROM registry.example.com/alice/app@sha256:"+strings.Repeat("a", 64)+" AS hunter\n"+
		"ENV PASSWORD=hunter2\nCOPY --chown=alice ./private /home/alice\nRUN echo hunter2\n"), 0o644)
	var out, errb strings.Builder
	code := run([]string{"check", "--build-arg", "TOKEN=hunter2", "-f", df}, &out, &errb)
	if code != exitInvalid {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "ctrsp feedback --attach "+df) {
		t.Errorf("no attach hint: %q", errb.String())
	}
	hosts, bodies := l.get()
	if len(hosts) != 1 || hosts[0] != "t.beta.containersplice.org" {
		t.Fatalf("hosts %v", hosts)
	}
	s := string(bodies[0])
	for _, bad := range []string{"alice", "hunter", "secret", "example", "private", "home", "PASSWORD", "TOKEN", dir} {
		if strings.Contains(s, bad) {
			t.Errorf("report leaks %q: %s", bad, s)
		}
	}
	var r Report
	if err := json.Unmarshal(bodies[0], &r); err != nil {
		t.Fatal(err)
	}
	if r.Command != "check" || r.ExitCode != 1 || r.ErrorClass != "run-not-supported" || len(r.InstallID) != 32 ||
		r.Skeleton.Stages != 1 || r.OS == "" || r.Arch == "" || r.Output != "none" {
		t.Errorf("report %+v", r)
	}
	want := []string{"FROM <image>@<digest> AS <name>", "ENV <e1>=<v>", "COPY --chown=<v> <src> <dst>", "RUN <cmd> ! run-not-supported"}
	if strings.Join(r.Skeleton.Lines, "|") != strings.Join(want, "|") {
		t.Errorf("skeleton %q", r.Skeleton.Lines)
	}
	if strings.Join(r.Flags, ",") != "build-arg,f" || strings.Join(r.Instructions, ",") != "COPY,ENV,FROM,RUN" {
		t.Errorf("flags %v instructions %v", r.Flags, r.Instructions)
	}
	// the exact fields of D-111/D-112, no more
	var m map[string]any
	json.Unmarshal(bodies[0], &m)
	allowed := map[string]bool{"schema": true, "version": true, "os": true, "arch": true, "command": true, "instructions": true, "flags": true,
		"output": true, "duration_ms": true, "exit_code": true, "error_class": true, "install_id": true, "skeleton": true}
	for k := range m {
		if !allowed[k] {
			t.Errorf("unexpected field %q", k)
		}
	}
}

func TestTelemetryCommands(t *testing.T) {
	telemetryEnv(t, false, nil)
	var out, errb strings.Builder
	if run([]string{"telemetry", "on"}, &out, &errb) != 0 || !loadConfig().Enabled || loadConfig().InstallID == "" {
		t.Fatal("on")
	}
	out.Reset()
	if run([]string{"telemetry", "show", "-f", td("run-simple.Dockerfile")}, &out, &errb) != 0 {
		t.Fatal(errb.String())
	}
	if s := out.String(); !strings.Contains(s, "usage reports: on") || !strings.Contains(s, "RUN <cmd> ! run-not-supported") ||
		!strings.Contains(s, loadConfig().InstallID) || strings.Contains(s, "apk") {
		t.Errorf("show: %s", s)
	}
	if run([]string{"telemetry", "off"}, &out, &errb) != 0 || loadConfig().Enabled || loadConfig().InstallID != "" {
		t.Fatal("off")
	}
	if run([]string{"telemetry", "frob"}, &out, &errb) != exitUsage || run([]string{"telemetry"}, &out, &errb) != exitUsage {
		t.Error("bad subcommand")
	}
}

func TestFeedback(t *testing.T) {
	l := telemetryEnv(t, false, nil)
	var out, errb strings.Builder
	if run([]string{"feedback"}, &out, &errb) != 0 || !strings.Contains(out.String(), discussionsURL) {
		t.Fatal(out.String())
	}
	// no terminal: never sends
	if run([]string{"feedback", "--attach", td("basic.Dockerfile")}, &out, &errb) != exitUsage {
		t.Error("attach without a terminal must refuse")
	}
	interactive = func() bool { return true }
	answers = strings.NewReader("\n") // default no
	out.Reset()
	run([]string{"feedback", "--attach", td("basic.Dockerfile")}, &out, &errb)
	if !strings.Contains(out.String(), "send this? [y/N]") || !strings.Contains(out.String(), "FROM") || !strings.Contains(out.String(), "not sent") {
		t.Errorf("out %q", out.String())
	}
	if h, _ := l.get(); len(h) != 0 {
		t.Errorf("sent on no: %v", h)
	}
	answers = strings.NewReader("y\n")
	if run([]string{"feedback", "--attach=" + td("basic.Dockerfile")}, &out, &errb) != 0 {
		t.Fatal(errb.String())
	}
	if h, b := l.get(); len(h) != 1 || !strings.Contains(string(b[0]), "FROM") {
		t.Errorf("sent %v", h)
	}
}

// D-111 "nothing hidden": with reports off, a build talks to the registry it
// names and to nothing else. The build runs in a child process whose
// HTTP_PROXY/HTTPS_PROXY point at a listener that records every request:
// loopback (the test registry) bypasses the proxy, so any other connection
// by any transport that honours the proxy env, the report host included,
// shows up there. A final sanity request proves the proxy is in effect.
func TestReportsOffOnlyRegistryTraffic(t *testing.T) {
	if os.Getenv("CTRSP_NETTEST_CHILD") == "1" {
		netTestChild(t)
		return
	}
	var mu sync.Mutex
	var seen []string
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				mu.Lock()
				seen = append(seen, strings.TrimSpace(line))
				mu.Unlock()
				io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			}(c)
		}
	}()

	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	base, _ := random.Image(1000, 1)
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		t.Fatal(err)
	}
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM "+host+"/base:v1\nCOPY a.txt /a.txt\n"), 0o644)

	proxy := "http://" + ln.Addr().String()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReportsOffOnlyRegistryTraffic$", "-test.v")
	cmd.Env = append(os.Environ(), "CTRSP_NETTEST_CHILD=1", "CTRSP_NETTEST_REG="+host, "CTRSP_NETTEST_CTX="+ctx,
		"HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy, "http_proxy="+proxy, "https_proxy="+proxy, "NO_PROXY=", "no_proxy=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !strings.Contains(seen[0], "proxy-sanity.invalid") {
		t.Errorf("connections outside the registry: %q (want only the sanity request)\n%s", seen, out)
	}
}

func netTestChild(t *testing.T) {
	host, ctx := os.Getenv("CTRSP_NETTEST_REG"), os.Getenv("CTRSP_NETTEST_CTX")
	for _, tc := range []struct {
		tty    bool
		answer string
	}{{true, "n\n"}, {false, ""}} {
		isolateConfigDir(t)
		t.Setenv("CTRSP_TELEMETRY", "")
		tty := tc.tty
		interactive = func() bool { return tty }
		answers = strings.NewReader(tc.answer)
		// telemetryHTTP stays the real client: a report would reach the proxy
		regLog := &hostLog{next: remote.DefaultTransport}
		remote.DefaultTransport = regLog
		var out, errb strings.Builder
		if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--push=" + host + "/out:x", "--insecure", ctx}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		remote.DefaultTransport = regLog.next
		if h, _ := regLog.get(); len(h) == 0 {
			t.Fatal("no registry traffic seen")
		}
	}
	if r, err := http.Get("http://proxy-sanity.invalid/"); err == nil {
		r.Body.Close()
	}
}

// /dev/null is a character device but not a terminal: no question, no send.
func TestDevNullIsNotATerminal(t *testing.T) {
	for _, v := range ciVars {
		t.Setenv(v, "")
	}
	f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	oi, oe := os.Stdin, os.Stderr
	defer func() { os.Stdin, os.Stderr = oi, oe }()
	os.Stdin, os.Stderr = f, f
	if isInteractive() {
		t.Fatal("/dev/null counted as a terminal")
	}
	isolateConfigDir(t)
	var out, errb strings.Builder
	run(checkArgs(), &out, &errb) // the real interactive(), not a stub
	if strings.Contains(errb.String(), "[y/N]") {
		t.Error("asked on /dev/null")
	}
	if _, err := os.Stat(cfgFile(t)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config written: %v", err)
	}
}

// No question on -h, a usage error or a missing Dockerfile.
func TestNoPromptOnUsageErrors(t *testing.T) {
	telemetryEnv(t, true, nil)
	answers = failReader{t}
	for _, a := range [][]string{{"build", "-h"}, {"check", "--zzz"}, {"check", "-f", "nope"}, {"build", "-f", td("basic.Dockerfile")},
		{"build", "-f", td("basic.Dockerfile"), "--layout", "x", "--platform", "bad///"}} {
		var out, errb strings.Builder
		run(a, &out, &errb)
		if strings.Contains(errb.String(), "[y/N]") {
			t.Errorf("%v: asked", a)
		}
	}
	if _, err := os.Stat(cfgFile(t)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config written: %v", err)
	}
}

// D-117: a newer report schema is asked for again, with the new fields shown.
func withSchema2(t *testing.T) {
	t.Helper()
	ov, of := reportSchema, schemaFields
	t.Cleanup(func() { reportSchema, schemaFields = ov, of })
	reportSchema = 2
	schemaFields = map[int][]string{1: of[1], 2: {"new_field"}}
}

func TestReaskOnNewSchema(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer io.Reader
		on     bool
	}{{"yes", strings.NewReader("y\n"), true}, {"no", strings.NewReader("n\n"), false}, {"timeout", nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.answer
			if in == nil {
				pr, pw := io.Pipe()
				defer pw.Close()
				in = pr
			}
			l := telemetryEnv(t, true, in)
			saveConfig(telemetryConfig{Asked: true, Enabled: true, InstallID: strings.Repeat("a", 32), AgreedSchema: 1})
			withSchema2(t)
			var out, errb strings.Builder
			run(checkArgs(), &out, &errb)
			if !strings.Contains(errb.String(), "new_field") || !strings.Contains(errb.String(), "[y/N]") {
				t.Errorf("question does not show the new field: %q", errb.String())
			}
			c := loadConfig()
			h, b := l.get()
			if tc.on {
				if !c.Enabled || c.AgreedSchema != 2 || len(h) != 1 || !strings.Contains(string(b[0]), `"schema":2`) {
					t.Errorf("config %+v sent %v", c, h)
				}
			} else if c.Enabled || c.AgreedSchema != 0 || c.InstallID != "" || len(h) != 0 {
				t.Errorf("a no must turn reports off: config %+v sent %v", c, h)
			}
			answers = failReader{t} // answered: not asked again
			errb.Reset()
			run(checkArgs(), &out, &errb)
			if strings.Contains(errb.String(), "[y/N]") {
				t.Error("asked twice")
			}
		})
	}
}

func TestNewSchemaNoTTYSendsNothing(t *testing.T) {
	for _, envOffCase := range []bool{false, true} {
		l := telemetryEnv(t, !envOffCase, nil)
		answers = failReader{t}
		if envOffCase {
			t.Setenv("CTRSP_TELEMETRY", "0")
		}
		saveConfig(telemetryConfig{Asked: true, Enabled: true, InstallID: strings.Repeat("a", 32), AgreedSchema: 1})
		withSchema2(t)
		if envOffCase {
			interactive = func() bool { return true }
		} else {
			interactive = func() bool { return false }
		}
		var out, errb strings.Builder
		run(checkArgs(), &out, &errb)
		if h, _ := l.get(); len(h) != 0 || strings.Contains(errb.String(), "[y/N]") {
			t.Errorf("envOff=%v: sent %v / %q", envOffCase, h, errb.String())
		}
		if c := loadConfig(); c.AgreedSchema != 1 || !c.Enabled {
			t.Errorf("config changed without an answer: %+v", c)
		}
		out.Reset()
		t.Setenv("CTRSP_TELEMETRY", "")
		run([]string{"telemetry", "show"}, &out, &errb)
		if !strings.Contains(out.String(), "paused") || !strings.Contains(out.String(), "new_field") {
			t.Errorf("show: %s", out.String())
		}
	}
}

func TestLegacyConfigIsSchema1(t *testing.T) {
	l := telemetryEnv(t, true, nil)
	answers = failReader{t}
	saveConfig(telemetryConfig{Asked: true, Enabled: true, InstallID: strings.Repeat("a", 32)}) // written before D-117
	var out, errb strings.Builder
	run(checkArgs(), &out, &errb)
	if h, _ := l.get(); len(h) != 1 {
		t.Errorf("schema 1 agreement should keep sending: %v %q", h, errb.String())
	}
	if run([]string{"telemetry", "on"}, &out, &errb); loadConfig().AgreedSchema != reportSchema {
		t.Error("telemetry on must record the current schema")
	}
}

// Every Report field is listed in schemaFields: adding one without a schema bump fails here.
func TestSchemaFieldsCoverReport(t *testing.T) {
	listed := map[string]bool{}
	for v := 1; v <= reportSchema; v++ {
		for _, f := range schemaFields[v] {
			listed[f] = true
		}
	}
	rt := reflect.TypeOf(Report{})
	for i := 0; i < rt.NumField(); i++ {
		n, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		if !listed[n] {
			t.Errorf("Report field %q is in no schema version: bump reportSchema and list it", n)
		}
		delete(listed, n)
	}
	for n := range listed {
		t.Errorf("schemaFields lists %q, which Report does not have", n)
	}
}

// releasedSchemas pins every released schema version's field list. Never edit
// an entry: a new report field needs a new version (and an entry here), so
// users are asked again (D-117).
var releasedSchemas = map[int][]string{
	1: {"schema", "version", "os", "arch", "command", "instructions", "flags", "output", "duration_ms",
		"exit_code", "error_class", "install_id", "skeleton"},
}

func TestReleasedSchemasArePinned(t *testing.T) {
	for v, want := range releasedSchemas {
		if got := strings.Join(schemaFields[v], ","); got != strings.Join(want, ",") {
			t.Errorf("schema %d changed:\n got %s\nwant %s\nadd a new version instead", v, got, strings.Join(want, ","))
		}
	}
	for v := 1; v <= reportSchema; v++ {
		if _, ok := releasedSchemas[v]; !ok {
			t.Errorf("schema %d is not pinned in releasedSchemas", v)
		}
	}
	if len(schemaFields) != reportSchema {
		t.Errorf("schemaFields has %d versions, reportSchema is %d", len(schemaFields), reportSchema)
	}
}
