package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The image must not depend on, or show, where the files are on the build host:
// the same files in two folders give the same digest, and no output file holds
// the folder's name. FROM a directory context wrote its absolute path into the
// image history (found in the review of PR #262).
func TestImageDoesNotHoldHostPaths(t *testing.T) {
	for _, tc := range []struct {
		name, df string
		args     []string
	}{
		{"FROM a directory context", "FROM c\nCOPY a.txt /b\n", []string{"--build-context", "c=ctx"}},
		{"COPY --from a directory context", "FROM scratch\nCOPY --from=c a.txt /b\n", []string{"--build-context", "c=ctx"}},
		{"COPY and ADD", "FROM scratch\nCOPY a.txt /b\nADD a.txt /c\n", nil},
		{"provenance", "FROM c\nCOPY a.txt /b\n", []string{"--build-context", "c=ctx", "--provenance=mode=max"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var digests []string
			for _, host := range []string{"host-folder-one", "host-folder-two"} {
				dir := filepath.Join(t.TempDir(), host)
				if err := os.MkdirAll(filepath.Join(dir, "ctx"), 0o755); err != nil {
					t.Fatal(err)
				}
				for n, c := range map[string]string{"Dockerfile": tc.df, "a.txt": "a", "ctx/a.txt": "a"} {
					if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				t.Chdir(dir)
				lay := filepath.Join(t.TempDir(), "out")
				var out, errb bytes.Buffer
				args := append([]string{"build", "-q", "--layout", lay}, tc.args...)
				if code := run(append(args, "."), &out, &errb); code != 0 {
					t.Fatalf("exit %d: %s", code, errb.String())
				}
				digests = append(digests, strings.TrimSpace(out.String()))
				err := filepath.WalkDir(lay, func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					b, err := os.ReadFile(p)
					if err == nil && bytes.Contains(b, []byte(host)) {
						t.Errorf("%s holds the host folder name", filepath.Base(p))
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.name != "provenance" && digests[0] != digests[1] { // provenance holds the build time
				t.Errorf("digest depends on the folder: %v", digests)
			}
		})
	}
}
