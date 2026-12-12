package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// "cd c:\myapp" and "ctrsp build ." where the folder is stored as C:\MyApp: the
// sources were refused as outside the build context (found on Windows Server
// 2025 with v0.1.0-beta.6).
func TestRelativeContextInDifferentLetterCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("file names are case-sensitive here")
	}
	dir := filepath.Join(t.TempDir(), "MyApp")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n, c := range map[string]string{"src/f.txt": "x", "Dockerfile": "FROM scratch\nCOPY src /s/\nCOPY src/f.txt /g/\n"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lay := filepath.Join(t.TempDir(), "out")
	t.Chdir(strings.ToLower(dir))
	var out, errb bytes.Buffer
	if code := run([]string{"build", "-q", "--layout", lay, "."}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}

// The context directory is the one the OS and Docker use when its path goes
// through a symlink: lex/link points to phys/sub, so lex/link/.. is phys, not
// lex (compared with docker buildx 0.30.1 in the review of PR #262).
func TestContextThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows removes .. as text; symlinks need a privilege")
	}
	top := t.TempDir()
	for _, d := range []string{"lex", "phys/sub"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const df = "FROM scratch\nCOPY . /o/\n"
	for n, c := range map[string]string{
		"lex/from-lex": "", "lex/secret": "", "lex/Dockerfile": df, "lex/.dockerignore": "Dockerfile\n.dockerignore\nlink\n",
		"phys/from-phys": "", "phys/secret": "", "phys/Dockerfile": df, "phys/.dockerignore": "Dockerfile\n.dockerignore\nsub\nsecret\n",
		"phys/sub/from-sub": "", "phys/sub/Dockerfile": df, "phys/sub/.dockerignore": "Dockerfile\n.dockerignore\n",
		"X": df, "Y": "FROM scratch\nCOPY --from=c from-phys /o/\n",
	} {
		if err := os.WriteFile(filepath.Join(top, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../phys/sub", filepath.Join(top, "lex/link")); err != nil {
		t.Fatal(err)
	}
	abs := func(p string) string { return top + "/" + p } // filepath.Join would remove "link/.."
	for _, tc := range []struct {
		name, cwd string
		args      []string
		want      string
	}{
		{"link/.. with -f", "lex", []string{"-f", abs("X"), "link/.."}, "o/from-phys"},
		{"absolute link/.. with -f", "", []string{"-f", abs("X"), abs("lex/link/..")}, "o/from-phys"},
		{"link/..", "lex", []string{"link/.."}, "o/from-phys"},
		{"-C link/..", "lex", []string{"-C", "link/.."}, "o/from-phys"},
		{".. from a symlinked folder", "lex/link", []string{".."}, "o/from-phys"},
		{". in a symlinked folder", "lex/link", []string{"."}, "o/from-sub"},
		{"the symlink itself", "lex", []string{"link"}, "o/from-sub"},
		{"no context, -f ../Dockerfile from a symlinked folder", "lex/link", []string{"-f", "../Dockerfile"}, "o/from-phys"},
		{"no context, -f link/../Dockerfile", "lex", []string{"-f", "link/../Dockerfile"}, "o/from-phys"},
		{"--build-context link/..", "lex", []string{"-f", abs("Y"), "--build-context", "c=link/..", "."}, "o/from-phys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(filepath.Join(top, tc.cwd)) // sets PWD to the path through the symlink, as a shell does
			lay := filepath.Join(t.TempDir(), "out")
			var out, errb bytes.Buffer
			if code := run(append([]string{"build", "-q", "--layout", lay}, tc.args...), &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			if got := strings.Join(exFiles(t, lay), " "); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The Dockerfile path in the provenance stays relative to the context when only
// one of the two paths was resolved, and never names a directory outside it.
func TestConfigPathWithResolvedContext(t *testing.T) {
	top := t.TempDir()
	for _, d := range []string{"app/docker", "app/sub", "other"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(filepath.Join(top, "app", "sub"))
	for _, tc := range []struct{ file, ctx, want string }{
		{"../docker/Dockerfile", physicalDir(".."), "docker/Dockerfile"},
		{"../docker/Dockerfile", "..", "docker/Dockerfile"},
		{"Dockerfile", ".", "Dockerfile"},
		{"../../other/Dockerfile", physicalDir(".."), "Dockerfile"},
		{"stdin", physicalDir(".."), "stdin"},
	} {
		if got := configPath(tc.file, tc.ctx); got != tc.want {
			t.Errorf("configPath(%q, %q) = %q, want %q", tc.file, tc.ctx, got, tc.want)
		}
	}
}
