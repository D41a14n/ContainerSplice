package main

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"containersplice.org/containersplice/internal/image"
)

var exTree = map[string]string{
	"a.txt": "a", "b.log": "b", "top.txt": "t",
	"sub/c.txt": "c", "sub/d.log": "d", "sub/deep/e.log": "e", "sub/deep/f.txt": "f",
}

func exBuild(t *testing.T, df string, files map[string]string) (int, string, string) {
	t.Helper()
	ctx := t.TempDir()
	for n, c := range files {
		p := filepath.Join(ctx, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dfp := filepath.Join(t.TempDir(), "Dockerfile") // outside the context, so "COPY . /o/" copies only the tree
	os.WriteFile(dfp, []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	var out, errb bytes.Buffer
	code := run([]string{"build", "-C", ctx, "-f", dfp, "--layout", lay}, &out, &errb)
	return code, errb.String(), lay
}

// exFiles lists the regular files of the last layer, sorted.
func exFiles(t *testing.T, lay string) []string {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := img.Layers()
	rc, err := ls[len(ls)-1].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var names []string
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			names = append(names, h.Name)
		}
	}
	sort.Strings(names)
	return names
}

// TestCopyExcludeMatchesDocker pins results measured with Docker 29.9.2 (BuildKit) on exTree.
func TestCopyExcludeMatchesDocker(t *testing.T) {
	tests := []struct {
		name, copy, want string
	}{
		{"star does not cross slash", "--exclude=*.log . /o/", "o/a.txt o/sub/c.txt o/sub/d.log o/sub/deep/e.log o/sub/deep/f.txt o/top.txt"},
		{"double star", "--exclude=**/*.log . /o/", "o/a.txt o/sub/c.txt o/sub/deep/f.txt o/top.txt"},
		{"directory name drops the subtree", "--exclude=sub . /o/", "o/a.txt o/b.log o/top.txt"},
		{"trailing slash", "--exclude=sub/ . /o/", "o/a.txt o/b.log o/top.txt"},
		{"nested directory", "--exclude=sub/deep . /o/", "o/a.txt o/b.log o/sub/c.txt o/sub/d.log o/top.txt"},
		{"nested glob", "--exclude=sub/deep/*.log . /o/", "o/a.txt o/b.log o/sub/c.txt o/sub/d.log o/sub/deep/f.txt o/top.txt"},
		{"one level glob", "--exclude=*/*.log . /o/", "o/a.txt o/b.log o/sub/c.txt o/sub/deep/e.log o/sub/deep/f.txt o/top.txt"},
		{"question mark", "--exclude=?.txt . /o/", "o/b.log o/sub/c.txt o/sub/d.log o/sub/deep/e.log o/sub/deep/f.txt o/top.txt"},
		{"character class", "--exclude=[ab].* . /o/", "o/sub/c.txt o/sub/d.log o/sub/deep/e.log o/sub/deep/f.txt o/top.txt"},
		{"sub/** keeps sub itself", "--exclude=sub/** . /o/", "o/a.txt o/b.log o/top.txt"},
		{"everything", "--exclude=* . /o/", ""},
		{"any depth directory", "--exclude=**/deep . /o/", "o/a.txt o/b.log o/sub/c.txt o/sub/d.log o/top.txt"},
		{"several flags add up", "--exclude=*.log --exclude=a.txt . /o/", "o/sub/c.txt o/sub/d.log o/sub/deep/e.log o/sub/deep/f.txt o/top.txt"},
		{"relative to the source directory, not the context", "--exclude=sub/*.log sub /o/", "o/c.txt o/d.log o/deep/e.log o/deep/f.txt"},
		{"source directory: pattern relative to it", "--exclude=*.log sub /o/", "o/c.txt o/deep/e.log o/deep/f.txt"},
		{"source with trailing slash", "--exclude=*.txt sub/ /o/", "o/d.log o/deep/e.log o/deep/f.txt"},
		{"directory pattern inside the source", "--exclude=deep sub /o/", "o/c.txt o/d.log"},
		{"pattern with trailing slash inside the source", "--exclude=deep/ sub /o/", "o/c.txt o/d.log"},
		{"file sources are never filtered", "--exclude=b.log b.log a.txt /o/", "o/a.txt o/b.log"},
		{"wildcard-matched files are never filtered", "--exclude=*.log *.log /o/", "o/b.log"},
		{"single file source named by the pattern", "--exclude=d.log sub/d.log /o/", "o/d.log"},
		{"several directory sources", "--exclude=*.log sub sub/deep /o/", "o/c.txt o/deep/e.log o/deep/f.txt o/f.txt"},
		{"with a dot destination and WORKDIR", "--exclude=*.log sub .", "w/c.txt w/deep/e.log w/deep/f.txt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, errs, lay := exBuild(t, "FROM scratch\nWORKDIR /w\nCOPY "+tc.copy+"\n", exTree)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			got := strings.Join(exFiles(t, lay), " ")
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestCopyExcludeWithDockerignore(t *testing.T) {
	files := map[string]string{}
	for k, v := range exTree {
		files[k] = v
	}
	files[".dockerignore"] = "top.txt\nsub/deep\n"
	code, errs, lay := exBuild(t, "FROM scratch\nCOPY --exclude=*.log . /o/\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	got := strings.Join(exFiles(t, lay), " ")
	// .dockerignore removes top.txt and sub/deep, --exclude removes b.log; .dockerignore itself is not ignored
	if got != "o/.dockerignore o/a.txt o/sub/c.txt o/sub/d.log" {
		t.Errorf("got %s", got)
	}
	// a "!" rule in .dockerignore keeps working next to --exclude
	files[".dockerignore"] = "sub\n!sub/c.txt\n"
	code, errs, lay = exBuild(t, "FROM scratch\nCOPY --exclude=*.log . /o/\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := strings.Join(exFiles(t, lay), " "); got != "o/.dockerignore o/a.txt o/sub/c.txt o/top.txt" {
		t.Errorf("with negation: %s", got)
	}
}

func TestCopyExcludeRefusals(t *testing.T) {
	tests := map[string]string{
		"COPY --exclude=!a.txt . /o/\n":             "negated",
		"COPY --exclude=/a.txt . /o/\n":             "leading '/'",
		"COPY --exclude=./a.txt . /o/\n":            "leading '/'",
		"COPY --exclude=../a.txt . /o/\n":           "'..'",
		"COPY --exclude=[ . /o/\n":                  "--exclude",
		"COPY --parents --exclude=*.log . /o/\n":    "not wired",
		"COPY --exclude=*.log <<EOF /o/f\nx\nEOF\n": "",
	}
	for cp, want := range tests {
		code, errs, _ := exBuild(t, "FROM scratch\n"+cp, exTree)
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %q (want %q)", cp, code, errs, want)
		}
	}
	// --from stays not wired
	code, errs, _ := exBuild(t, "FROM scratch AS s\nCOPY a.txt /a\nFROM scratch\nCOPY --from=s --exclude=*.log /a /o/\n", exTree)
	if code == 0 || !strings.Contains(errs, "not wired") {
		t.Errorf("--from: exit %d %s", code, errs)
	}
}

func TestCopyExcludeDeterministic(t *testing.T) {
	df := "FROM scratch\nCOPY --exclude=**/*.log --chown=1:2 --chmod=0644 . /o/\n"
	run1 := func() string {
		ctx := t.TempDir()
		for n, c := range exTree {
			p := filepath.Join(ctx, n)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(c), 0o644)
		}
		dfp := filepath.Join(t.TempDir(), "Dockerfile")
		os.WriteFile(dfp, []byte(df), 0o644)
		var out, errb bytes.Buffer
		if c := run([]string{"build", "-C", ctx, "-f", dfp, "--layout", filepath.Join(t.TempDir(), "o")}, &out, &errb); c != 0 {
			t.Fatalf("exit %d %s", c, errb.String())
		}
		return strings.TrimSpace(out.String())
	}
	if a, b := run1(), run1(); a != b || !strings.HasPrefix(a, "sha256:") {
		t.Errorf("%q vs %q", a, b)
	}
}
