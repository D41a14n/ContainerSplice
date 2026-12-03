package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// basicRegistry is an in-memory registry that requires tester:s3cret.
func basicRegistry(t *testing.T) string {
	t.Helper()
	h := registry.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "tester" || p != "s3cret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func runLogin(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	old := loginStdin
	loginStdin = strings.NewReader(stdin)
	defer func() { loginStdin = old }()
	var out, errb bytes.Buffer
	rc := runCmd(args, &out, &errb)
	return rc, out.String(), errb.String()
}

func TestLoginLogout(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	host := basicRegistry(t)
	cfg := filepath.Join(dir, "config.json")

	rc, _, errs := runLogin(t, "wrong\n", "login", host, "-u", "tester", "--password-stdin")
	if rc != 1 || strings.Contains(errs, "wrong") {
		t.Fatalf("bad password: rc=%d stderr=%q", rc, errs)
	}
	if _, err := os.Stat(cfg); err == nil {
		t.Fatal("config.json written after a failed login")
	}

	rc, out, errs := runLogin(t, "s3cret\n", "login", host, "-u", "tester", "--password-stdin")
	if rc != 0 || strings.Contains(out+errs, "s3cret") {
		t.Fatalf("login: rc=%d out=%q err=%q", rc, out, errs)
	}
	fi, err := os.Stat(cfg)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.json: %v %v", fi, err)
	}
	b, _ := os.ReadFile(cfg)
	want := "{\n\t\"auths\": {\n\t\t\"" + host + "\": {\n\t\t\t\"auth\": \"dGVzdGVyOnMzY3JldA==\"\n\t\t}\n\t}\n}"
	if string(b) != want {
		t.Fatalf("config.json =\n%s\nwant\n%s", b, want)
	}

	// The saved login is what ctrsp build --push uses (authn.DefaultKeychain).
	ref, _ := name.ParseReference(host + "/x:1")
	img, _ := random.Image(64, 1)
	if err := remote.Write(ref, img, remote.WithAuthFromKeychain(authn.DefaultKeychain)); err != nil {
		t.Fatalf("push with saved login: %v", err)
	}

	if rc, _, errs := runLogin(t, "", "logout", host); rc != 0 {
		t.Fatalf("logout: %d %s", rc, errs)
	}
	b, _ = os.ReadFile(cfg)
	if strings.Contains(string(b), host) {
		t.Fatalf("logout left %s", b)
	}
}

func TestLoginUsageErrors(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	for _, args := range [][]string{
		{"login"},
		{"login", "r.example"},
		{"login", "r.example", "-u", "a"},
		{"login", "r.example", "-u", "a", "-p", "x"},
		{"login", "r.example", "--password=x"},
		{"login", "a", "b", "-u", "a", "--password-stdin"},
		{"login", "r.example", "--bogus"},
		{"logout"},
	} {
		if rc, _, _ := runLogin(t, "pw", args...); rc != exitUsage {
			t.Errorf("%v: rc=%d, want %d", args, rc, exitUsage)
		}
	}
	if rc, _, _ := runLogin(t, "\n", "login", "r.example", "-u", "a", "--password-stdin"); rc != exitUsage {
		t.Errorf("empty password: rc=%d", rc)
	}
	if rc, out, _ := runLogin(t, "", "help", "login"); rc != 0 || !strings.Contains(out, "--password-stdin") {
		t.Errorf("help login: %d %q", rc, out)
	}
}

func TestLoginNarrowsExistingMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := basicRegistry(t)
	if rc, _, e := runLogin(t, "s3cret\r\n", "login", host, "-u", "tester", "--password-stdin"); rc != 0 {
		t.Fatal(e)
	}
	if fi, _ := os.Stat(cfg); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestReadPasswordTrimsLikeDocker(t *testing.T) {
	for in, want := range map[string]string{"pw": "pw", "pw\n": "pw", "pw\r\n": "pw", "pw\n\n": "pw\n"} {
		if got, _ := readPassword(strings.NewReader(in)); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestLoginKeyHub(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io": hubKey, "index.docker.io": hubKey, "registry-1.docker.io": hubKey,
		"https://index.docker.io/v1/": hubKey, "ghcr.io": "ghcr.io",
		"https://ghcr.io/": "ghcr.io", "localhost:5000": "localhost:5000",
	} {
		if _, got, err := loginKey(in); err != nil || got != want {
			t.Errorf("loginKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// TestLoginMatchesDocker compares with the real docker CLI when it is present.
func TestLoginMatchesDocker(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not installed")
	}
	host := basicRegistry(t)
	d1, d2 := t.TempDir(), t.TempDir()
	t.Setenv("DOCKER_CONFIG", d1)
	if rc, _, e := runLogin(t, "s3cret", "login", host, "-u", "tester", "--password-stdin"); rc != 0 {
		t.Fatal(e)
	}
	cmd := exec.Command("docker", "login", host, "-u", "tester", "--password-stdin")
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+d2)
	cmd.Stdin = strings.NewReader("s3cret")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("docker login unavailable here: %v %s", err, out)
	}
	a, _ := os.ReadFile(filepath.Join(d1, "config.json"))
	b, _ := os.ReadFile(filepath.Join(d2, "config.json"))
	if !bytes.Equal(a, b) {
		t.Fatalf("ctrsp:\n%s\ndocker:\n%s", a, b)
	}
}
