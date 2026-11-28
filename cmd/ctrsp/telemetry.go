package main

// Opt-in usage reports (D-111) with a Dockerfile skeleton (D-112). Off by
// default. ctrsp asks once, on an interactive terminal only, and never asks or
// sends without one (CI, scripts) or with CTRSP_TELEMETRY=0. Experimental.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"

	"containersplice.org/containersplice/internal/dockerfile"
)

const (
	telemetryURL   = "https://t.beta.containersplice.org/v1/report"
	feedbackURL    = "https://t.beta.containersplice.org/v1/feedback"
	discussionsURL = "https://github.com/D41a14n/ContainerSplice/discussions"
	maxAttach      = 64 << 10
)

// Test hooks.
var (
	interactive             = isInteractive
	promptWait              = 10 * time.Second
	sendTimeout             = 1500 * time.Millisecond
	telemetryHTTP           = &http.Client{Transport: http.DefaultTransport}
	answers       io.Reader = os.Stdin // y/N answers
	openBrowser             = func(url string) {
		var c *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			c = exec.Command("open", url)
		case "windows":
			c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
		default:
			c = exec.Command("xdg-open", url)
		}
		_ = c.Start()
	}
	now = time.Now
)

// usageRec collects, during one command, what a report may hold.
type usageRec struct {
	flags  []string
	output string
	file   string
	source []byte
	errs   dockerfile.ErrorList
	// beforeWork, if set, runs once the command line is valid and the
	// Dockerfile is read, before any parsing or network work.
	beforeWork func()
}

func (u *usageRec) ready() {
	if f := u.beforeWork; f != nil {
		u.beforeWork = nil
		f()
	}
}

var rec = &usageRec{}

func (u *usageRec) setFlags(set map[string]bool) {
	u.flags = u.flags[:0]
	for n := range set {
		u.flags = append(u.flags, n)
	}
	sort.Strings(u.flags)
}

func outputType(cmd, layout, push, tarFile, ociDir, fsTar, fsDir string) string {
	switch {
	case cmd != "build":
		return "none"
	case ociDir != "" || layout != "":
		return "oci"
	case push != "":
		return "registry"
	case tarFile != "":
		return "docker"
	case fsDir != "":
		return "local"
	case fsTar != "":
		return "tar"
	}
	return "none"
}

// Report schema (D-117). reportSchema is the current version; schemaFields
// lists the JSON fields each version added. A user who agreed to an older
// version is asked again, with the new fields shown, before anything of the
// newer report is sent. Bump reportSchema and add an entry whenever Report
// gains a field. Variables for tests.
var (
	reportSchema = 1
	schemaFields = map[int][]string{
		1: {"schema", "version", "os", "arch", "command", "instructions", "flags", "output", "duration_ms",
			"exit_code", "error_class", "install_id", "skeleton"},
	}
)

// newFields are the fields added after schema version agreed.
func newFields(agreed int) []string {
	var out []string
	for v := agreed + 1; v <= reportSchema; v++ {
		out = append(out, schemaFields[v]...)
	}
	return out
}

// Report is exactly what is sent; telemetry show prints it.
type Report struct {
	Schema       int                 `json:"schema"`
	Version      string              `json:"version"`
	OS           string              `json:"os"`
	Arch         string              `json:"arch"`
	Command      string              `json:"command"`
	Instructions []string            `json:"instructions"`
	Flags        []string            `json:"flags"`
	Output       string              `json:"output"`
	DurationMS   int64               `json:"duration_ms"`
	ExitCode     int                 `json:"exit_code"`
	ErrorClass   string              `json:"error_class,omitempty"`
	InstallID    string              `json:"install_id"`
	Skeleton     dockerfile.Skeleton `json:"skeleton"`
}

func makeReport(cmd string, u *usageRec, d time.Duration, code int, id string) Report {
	r := Report{Schema: reportSchema, Version: versionString(), OS: runtime.GOOS, Arch: runtime.GOARCH, Command: cmd,
		Flags: append([]string{}, u.flags...), Output: u.output, DurationMS: d.Milliseconds(),
		ExitCode: code, InstallID: id, Instructions: []string{}}
	if r.Output == "" {
		r.Output = "none"
	}
	if len(u.errs) > 0 {
		r.ErrorClass = string(u.errs[0].Class)
	}
	if u.source != nil {
		r.Skeleton = dockerfile.MakeSkeleton(u.source, u.errs)
	}
	if r.Skeleton.Lines == nil {
		r.Skeleton.Lines = []string{}
	}
	seen := map[string]bool{}
	for _, l := range r.Skeleton.Lines {
		w, _, _ := strings.Cut(l, " ")
		if !seen[w] && !strings.HasPrefix(w, "<") {
			seen[w] = true
			r.Instructions = append(r.Instructions, w)
		}
	}
	sort.Strings(r.Instructions)
	return r
}

// encodeReport is the JSON of r, with <placeholders> unescaped.
func encodeReport(r Report, indent string) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	_ = e.Encode(r)
	return b.Bytes()
}

// versionString is the bare version, without the commit or paths.
func versionString() string {
	if version != "" {
		return version
	}
	return "dev"
}

// ---- settings ----

type telemetryConfig struct {
	Asked     bool   `json:"asked"`
	Enabled   bool   `json:"enabled"`
	InstallID string `json:"install_id,omitempty"`
	// AgreedSchema is the report schema the user said yes to (D-117).
	AgreedSchema int `json:"agreed_schema,omitempty"`
}

// needsAnswer: no answer yet, or reports are on but the report gained fields since
// the user agreed (newFields lists what the question then shows).
func (c telemetryConfig) needsAnswer() bool {
	return !c.Asked || (c.Enabled && c.AgreedSchema < reportSchema)
}

// mayShip: on, and agreed to the current report.
func (c telemetryConfig) mayShip() bool {
	return c.Enabled && c.InstallID != "" && c.AgreedSchema >= reportSchema
}

func telemetryConfigPath() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "ctrsp", "telemetry.json"), nil
}

func loadConfig() telemetryConfig {
	var c telemetryConfig
	p, err := telemetryConfigPath()
	if err != nil {
		return c
	}
	b, err := os.ReadFile(p)
	if err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if c.Enabled && c.AgreedSchema == 0 {
		c.AgreedSchema = 1 // saved before D-117: the yes covered the schema 1 fields
	}
	return c
}

func saveConfig(c telemetryConfig) error {
	p, err := telemetryConfigPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

func enable(c *telemetryConfig, on bool) {
	c.Asked, c.Enabled = true, on
	c.AgreedSchema = 0
	if on {
		c.AgreedSchema = reportSchema
	}
	if on && c.InstallID == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		c.InstallID = hex.EncodeToString(b)
	}
	if !on {
		c.InstallID = "" // a later "on" starts a new, unlinked ID
	}
}

// envOff: CTRSP_TELEMETRY=0 (or false/off/no) disables everything.
func envOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CTRSP_TELEMETRY"))) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}

var ciVars = []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "BUILDKITE", "JENKINS_URL", "TF_BUILD", "CIRCLECI",
	"TRAVIS", "TEAMCITY_VERSION", "CODEBUILD_BUILD_ID", "BITBUCKET_BUILD_NUMBER", "DRONE", "WOODPECKER"}

func inCI() bool {
	for _, v := range ciVars {
		if os.Getenv(v) != "" {
			return true
		}
	}
	return false
}

// isTerminal is a real terminal check (termios / console mode); /dev/null and
// other character devices are not terminals.
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// isInteractive: a person at a terminal (stdin and stderr), not CI.
func isInteractive() bool {
	return isTerminal(os.Stdin) && isTerminal(os.Stderr) && !inCI()
}

// ---- run wrapper ----

func run(args []string, stdout, stderr io.Writer) int {
	rec = &usageRec{}
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	reportable := cmd == "build" || cmd == "check"
	active := reportable && !envOff() && interactive()
	var cfg telemetryConfig
	if active {
		cfg = loadConfig()
		// Asked from runCmd once the flags are valid and the Dockerfile was
		// read: never on -h, a usage error or a missing file, nor with -f -.
		rec.beforeWork = func() {
			if !cfg.needsAnswer() || rec.file == "stdin" {
				return
			}
			q := "ctrsp: help the beta by sending anonymous usage reports (no paths, names or values;\n" +
				"  see 'ctrsp telemetry show')? [y/N] "
			if cfg.Asked { // on, but the report gained fields: a "no" turns reports off
				q = "ctrsp: usage reports now also hold: " + strings.Join(newFields(cfg.AgreedSchema), ", ") +
					"\n  (see 'ctrsp telemetry show'). Keep sending reports? [y/N] "
			}
			enable(&cfg, ask(stderr, q, promptWait))
			if err := saveConfig(cfg); err != nil {
				fmt.Fprintln(stderr, "ctrsp: note: could not save the answer:", err)
			}
		}
	}
	start := now()
	code := runCmd(args, stdout, stderr)
	if active && code == exitInvalid && rec.file != "" && rec.file != "stdin" {
		fmt.Fprintf(stderr, "ctrsp: to show us this Dockerfile (you see it and confirm first): ctrsp feedback --attach %s\n", rec.file)
	}
	if active && cfg.mayShip() {
		r := makeReport(cmd, rec, now().Sub(start), code, cfg.InstallID)
		post(telemetryURL, encodeReport(r, "")) // short timeout, errors ignored
	}
	return code
}

// ask prints q and waits up to wait (0: forever) for y/yes. No answer is no.
func ask(w io.Writer, q string, wait time.Duration) bool {
	fmt.Fprint(w, q)
	ch := make(chan string, 1)
	in := answers
	// On a timeout this goroutine stays blocked in Read on the terminal. That
	// is harmless: ctrsp asks only when the Dockerfile does not come from
	// stdin, nothing else reads stdin afterwards, and the process exits after
	// the command. A line typed later is simply discarded.
	go func() {
		s, _ := bufio.NewReader(in).ReadString('\n')
		ch <- s
	}()
	var timeout <-chan time.Time
	if wait > 0 {
		timeout = time.After(wait)
	}
	select {
	case s := <-ch:
		a := strings.ToLower(strings.TrimSpace(s))
		return a == "y" || a == "yes"
	case <-timeout:
		fmt.Fprintln(w, "\nctrsp: no answer: usage reports stay off ('ctrsp telemetry on' turns them on)")
		return false
	}
}

func post(url string, body []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ctrsp")
	resp, err := telemetryHTTP.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("server answered %s", resp.Status)
	}
	return nil
}

// ---- commands ----

const telemetryUsage = `usage: ctrsp telemetry on|off|show [-f Dockerfile]

Opt-in anonymous usage reports (Experimental). Off until you say yes.
  on     send a report after each build or check on this terminal
  off    send nothing (and forget the install ID)
  show   print the state and the exact report a check of the Dockerfile would send

A report holds: version, OS, CPU type, command, the flag names used, output type,
duration, exit code and error class, a random install ID, and the Dockerfile
skeleton: instruction and flag names, every value replaced (FROM <image>@<digest>).
Never paths, file or image names, registries, contents, environment or user names.
Nothing is asked or sent without a terminal (CI, scripts) or with CTRSP_TELEMETRY=0.
`

func telemetryCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		w, code := stdout, exitOK
		if len(args) == 0 {
			w, code = stderr, exitUsage
		}
		fmt.Fprint(w, telemetryUsage)
		return code
	}
	cfg := loadConfig()
	switch args[0] {
	case "on", "off":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "ctrsp telemetry %s: unexpected argument %q\n", args[0], args[1])
			return exitUsage
		}
		enable(&cfg, args[0] == "on")
		if err := saveConfig(cfg); err != nil {
			fmt.Fprintln(stderr, "ctrsp telemetry:", err)
			return exitUsage
		}
		fmt.Fprintf(stdout, "usage reports: %s\n", args[0])
		if args[0] == "on" && envOff() {
			fmt.Fprintln(stdout, "note: CTRSP_TELEMETRY=0 is set, so nothing is sent")
		}
		return exitOK
	case "show":
		file := "Dockerfile"
		rest := args[1:]
		switch {
		case len(rest) == 0:
		case len(rest) == 2 && (rest[0] == "-f" || rest[0] == "--file"):
			file = rest[1]
		default:
			fmt.Fprintf(stderr, "ctrsp telemetry show: unexpected arguments %q\n", rest)
			return exitUsage
		}
		state := "off"
		switch {
		case envOff():
			state = "off (CTRSP_TELEMETRY=0)"
		case cfg.Enabled && cfg.AgreedSchema < reportSchema:
			state = "paused: the report gained fields (" + strings.Join(newFields(cfg.AgreedSchema), ", ") +
				"); you are asked on the next run, or run 'ctrsp telemetry on'"
		case cfg.Enabled:
			state = "on"
		case !cfg.Asked:
			state = "off (not asked yet)"
		}
		fmt.Fprintf(stdout, "usage reports: %s\nendpoint: %s\n", state, telemetryURL)
		id := cfg.InstallID
		if id == "" {
			id = "<new random ID when turned on>"
		}
		u := &usageRec{flags: []string{"f"}, output: "none", file: file}
		if b, err := os.ReadFile(file); err == nil {
			u.source = b
			if _, perr := dockerfile.ParseWithOptions(bytes.NewReader(b), dockerfile.Options{File: file}); perr != nil {
				var l dockerfile.ErrorList
				if errors.As(perr, &l) {
					u.errs = l
				}
			}
		} else {
			fmt.Fprintf(stdout, "(no %s here: the skeleton below is empty)\n", file)
		}
		code := exitOK
		if len(u.errs) > 0 {
			code = exitInvalid
		}
		fmt.Fprintf(stdout, "report for 'ctrsp check -f %s':\n%s", file, encodeReport(makeReport("check", u, 0, code, id), "  "))
		return exitOK
	}
	fmt.Fprintf(stderr, "ctrsp telemetry: unknown subcommand %q\n\n%s", args[0], telemetryUsage)
	return exitUsage
}

const feedbackUsage = `usage: ctrsp feedback [--attach FILE]

Without flags: prints (and on a terminal opens) the discussion page
  ` + discussionsURL + `
--attach FILE: shows FILE (a Dockerfile) and sends it to the ctrsp developers
  only if you answer y to "send this? [y/N]". Asked every time; never sent by itself.
`

func feedbackCmd(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprintln(stdout, discussionsURL)
		if interactive() {
			openBrowser(discussionsURL)
		}
		return exitOK
	case args[0] == "-h" || args[0] == "--help":
		fmt.Fprint(stdout, feedbackUsage)
		return exitOK
	}
	file := ""
	switch {
	case len(args) == 2 && (args[0] == "--attach" || args[0] == "-attach"):
		file = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--attach="):
		file = strings.TrimPrefix(args[0], "--attach=")
	default:
		fmt.Fprint(stderr, feedbackUsage)
		return exitUsage
	}
	if envOff() {
		fmt.Fprintln(stderr, "ctrsp feedback: CTRSP_TELEMETRY=0 is set: nothing is sent; share the file on "+discussionsURL)
		return exitUsage
	}
	if !interactive() {
		fmt.Fprintln(stderr, "ctrsp feedback --attach needs a terminal to ask before sending; nothing was sent")
		return exitUsage
	}
	b, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "ctrsp feedback:", err)
		return exitUsage
	}
	if len(b) > maxAttach {
		fmt.Fprintf(stderr, "ctrsp feedback: %s is larger than %d KiB; share it on %s\n", file, maxAttach>>10, discussionsURL)
		return exitUsage
	}
	fmt.Fprintf(stdout, "----- %s -----\n%s", file, b)
	if len(b) > 0 && b[len(b)-1] != '\n' {
		fmt.Fprintln(stdout)
	}
	fmt.Fprintln(stdout, "----- end -----")
	if !ask(stdout, "send this? [y/N] ", 0) {
		fmt.Fprintln(stdout, "not sent")
		return exitOK
	}
	body, _ := json.Marshal(map[string]string{"version": versionString(), "dockerfile": string(b)})
	if err := post(feedbackURL, body); err != nil {
		fmt.Fprintf(stderr, "ctrsp feedback: not sent (%v); you can share it on %s\n", err, discussionsURL)
		return exitUsage
	}
	fmt.Fprintln(stdout, "sent, thank you")
	return exitOK
}
