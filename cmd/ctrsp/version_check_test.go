package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"v0.1.0-beta.8", "v0.1.0-beta.9", -1},
		{"v0.1.0-beta.9", "v0.1.0-beta.10", -1}, // numerically, not as text
		{"v0.1.0-beta.10", "v0.1.0-beta.9", 1},
		{"v0.1.0-beta.8", "v0.1.0-beta.8", 0},
		{"v0.1.0-beta.8", "v0.1.0", -1}, // a release is above its pre-releases
		{"v0.1.0", "v0.1.0-beta.8", 1},
		{"v0.1.0", "v0.2.0", -1},
		{"v1.0.0", "v0.99.99", 1},
		{"v0.1.0-alpha", "v0.1.0-beta", -1},
		{"v0.1.0-beta", "v0.1.0-beta.1", -1}, // fewer fields sort first
		{"v0.1.0-1", "v0.1.0-beta", -1},      // numeric below alphanumeric
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestVersionCheckText(t *testing.T) {
	for _, c := range []struct{ cur, latest, want string }{
		{"v0.1.0-beta.8", "v0.1.0-beta.9", "newer than this version"},
		{"v0.1.0-beta.9", "v0.1.0-beta.9", "up to date"},
		{"v0.1.0-beta.10", "v0.1.0-beta.9", "this version is newer"},
		{"", "v0.1.0-beta.9", "development build"},
		{"(devel)", "v0.1.0-beta.9", "development build"},
	} {
		if got := versionCheckText(c.cur, c.latest); !strings.Contains(got, c.want) || !strings.Contains(got, c.latest) {
			t.Errorf("%q vs %q: %q, want it to contain %q", c.cur, c.latest, got, c.want)
		}
	}
}

// withLatest serves body with status at latestURL and sets the binary's version.
func withLatest(t *testing.T, status int, body, ver string) *int {
	t.Helper()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/ctrsp/latest" || r.Header.Get("User-Agent") != "ctrsp" ||
			r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected request %s %s %q", r.Method, r.URL, r.Header)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	oldURL, oldVer := latestURL, version
	latestURL, version = srv.URL+"/ctrsp/latest", ver
	t.Cleanup(func() { srv.Close(); latestURL, version = oldURL, oldVer })
	return &requests
}

func TestVersionCheckCommand(t *testing.T) {
	n := withLatest(t, 200, "v0.1.0-beta.9\n", "v0.1.0-beta.8")
	code, out, errs := runCLI("version", "--check")
	if code != 0 || !strings.HasPrefix(out, "ctrsp v0.1.0-beta.8") || !strings.Contains(out, "latest release: v0.1.0-beta.9 (newer than this version") || errs != "" {
		t.Errorf("exit %d out %q err %q", code, out, errs)
	}
	if *n != 1 {
		t.Errorf("%d requests, want 1", *n)
	}
}

func TestVersionWithoutCheckMakesNoRequest(t *testing.T) {
	n := withLatest(t, 200, "v0.1.0-beta.9\n", "v0.1.0-beta.8")
	if code, out, _ := runCLI("version"); code != 0 || strings.Contains(out, "latest release") {
		t.Errorf("exit %d out %q", code, out)
	}
	if *n != 0 {
		t.Errorf("plain version made %d requests", *n)
	}
	for _, args := range [][]string{{"version", "--check", "-h"}, {"version", "-h", "--check"}, {"version", "--check", "x"}, {"help", "version"}} {
		runCLI(args...)
	}
	if *n != 0 {
		t.Errorf("help or a bad argument made %d requests", *n)
	}
}

func TestVersionCheckRefusesRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("v9.9.9\n")) }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL+"/ctrsp/latest", http.StatusFound))
	defer srv.Close()
	oldURL, oldVer := latestURL, version
	latestURL, version = srv.URL+"/ctrsp/latest", "v0.1.0-beta.8"
	defer func() { latestURL, version = oldURL, oldVer }()
	if code, out, errs := runCLI("version", "--check"); code != 1 || strings.Contains(out, "v9.9.9") || !strings.Contains(errs, "redirect refused") {
		t.Errorf("exit %d out %q err %q", code, out, errs)
	}
}

func TestVersionCheckFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{404, "not found"},
		{200, "<html>maintenance</html>"},
		{200, ""},
		{200, "v0.1.0-beta.9\nextra"},
		{200, "v" + strings.Repeat("1", 200) + ".0.0"},
	} {
		withLatest(t, c.status, c.body, "v0.1.0-beta.8")
		code, out, errs := runCLI("version", "--check")
		if code != 1 || !strings.Contains(errs, "cannot read the latest version") || strings.Contains(out, "latest release") {
			t.Errorf("%d %q: exit %d out %q err %q", c.status, c.body, code, out, errs)
		}
	}
	// unreachable host
	old := latestURL
	latestURL = "http://127.0.0.1:1/ctrsp/latest"
	defer func() { latestURL = old }()
	if code, _, errs := runCLI("version", "--check"); code != 1 || !strings.Contains(errs, "cannot read the latest version") {
		t.Errorf("unreachable: exit %d err %q", code, errs)
	}
}

func TestVersionArgs(t *testing.T) {
	if code, _, errs := runCLI("version", "--chek"); code != 2 || !strings.Contains(errs, "unexpected argument") {
		t.Errorf("--chek: exit %d %q", code, errs)
	}
	for _, args := range [][]string{{"version", "-h"}, {"help", "version"}} {
		if code, out, _ := runCLI(args...); code != 0 || !strings.Contains(out, "--check") {
			t.Errorf("%v: exit %d %q", args, code, out)
		}
	}
}

func TestPseudoVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.0.0-20261227143311-1b2329b7923b":          true,
		"v0.0.0-20261227143311-1b2329b7923b+dirty":    true,
		"v0.1.1-0.20261227143311-1b2329b7923b":        true,
		"v0.1.0-beta.9.0.20261227143311-1b2329b7923b": true,
		"v0.1.0-beta.9": false,
		"v1.2.3":        false,
	} {
		if got := pseudoVersion.MatchString(v); got != want {
			t.Errorf("%s: %v, want %v", v, got, want)
		}
	}
}
