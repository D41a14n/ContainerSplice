package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildIn(t *testing.T, dockerfile string, extra ...string) (int, string, string, string) {
	t.Helper()
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("hello\n"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(dockerfile), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, extra...)
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, strings.TrimSpace(out.String()), errb.String(), lay
}

func TestBuildLayoutReproducible(t *testing.T) {
	df := "FROM scratch\nWORKDIR /app\nCOPY --chown=1:2 --chmod=0600 a.txt .\nENV A=1\nLABEL x=y\nEXPOSE 80\nUSER 1\nENTRYPOINT [\"/a\"]\nCMD [\"b\"]\n"
	c1, d1, e1, lay := buildIn(t, df)
	if c1 != 0 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("exit %d out %q err %s", c1, d1, e1)
	}
	if _, err := os.Stat(filepath.Join(lay, "index.json")); err != nil {
		t.Fatal(err)
	}
	c2, d2, _, _ := buildIn(t, df)
	if c2 != 0 || d1 != d2 {
		t.Errorf("not reproducible: %s vs %s", d1, d2)
	}
}

func TestBuildFailsLoudly(t *testing.T) {
	tests := map[string]string{
		"FROM scratch\nCOPY **/a.txt /x/\n":         "'**'",
		"FROM scratch\nCOPY --chown=bob a.txt /a\n": "no /etc/passwd",
		"FROM scratch\nCOPY ../x /a\n":              "outside the build context",
		"FROM scratch\nCOPY missing.txt /a\n":       "missing.txt",
	}
	for df, want := range tests {
		code, _, errs, _ := buildIn(t, df)
		if code != 1 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %s (want %q)", df, code, errs, want)
		}
	}
}
