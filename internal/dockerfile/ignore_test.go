package dockerfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIgnore(t *testing.T) {
	ig, err := ParseIgnore(strings.NewReader("# c\n*.log\nnode_modules\n!keep.log\n**/tmp\n\n/build\n"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"a.log": true, "keep.log": false, "node_modules/x/y.js": true, "src/a.go": false,
		"a/b/tmp": true, "build": true, "src/build": false, "build/out": true,
	} {
		got, err := ig.Excluded(path)
		if err != nil || got != want {
			t.Errorf("%s: got %v err %v, want %v", path, got, err, want)
		}
	}
}

func TestLoadIgnorePrefersDockerfileSpecific(t *testing.T) {
	dir := t.TempDir()
	df := filepath.Join(dir, "app.Dockerfile")
	os.WriteFile(filepath.Join(dir, ".dockerignore"), []byte("generic\n"), 0o644)
	ig, p, err := LoadIgnore(dir, df)
	if err != nil || filepath.Base(p) != ".dockerignore" {
		t.Fatalf("%v %s", err, p)
	}
	if ex, _ := ig.Excluded("generic"); !ex {
		t.Error("generic should be excluded")
	}
	os.WriteFile(df+".dockerignore", []byte("specific\n"), 0o644)
	ig, p, _ = LoadIgnore(dir, df)
	if filepath.Base(p) != "app.Dockerfile.dockerignore" {
		t.Fatal(p)
	}
	if ex, _ := ig.Excluded("generic"); ex {
		t.Error("generic must not apply")
	}
	ig, p, err = LoadIgnore(t.TempDir(), "nope")
	if err != nil || p != "" {
		t.Fatal(err, p)
	}
	if ex, _ := ig.Excluded("x"); ex {
		t.Error("empty ignore excludes nothing")
	}
}

func TestIgnoreBadPattern(t *testing.T) {
	if _, err := ParseIgnore(strings.NewReader("[\n")); err == nil {
		t.Error("want error for malformed pattern")
	}
}
