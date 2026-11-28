package image

import (
	"archive/tar"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
)

// FuzzCleanDest: for any destination string cleanDest either refuses it or
// returns a name that is relative, NUL-free, free of "." / ".." / empty
// segments, in canonical form (idempotent), and contains no backslash.
func FuzzCleanDest(f *testing.F) {
	for _, s := range []string{"", "/", ".", "..", "/..", "a/..", "a/../b", "../a", "/a/b/", "a//b", "a/./b", "\\..\\a", "a\\..\\b", "a\x00b", "/a/\x00", "a/b/..", "....//", "..\\", "a/.../b", " ..", ".. ", "a/ ../b", "%2e%2e/a", "‥/a", "a\nb", "�/..", strings.Repeat("a/", 5000)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, d string) {
		c, err := cleanDest(d)
		if err != nil {
			if c != "" {
				t.Fatalf("error with non-empty result %q", c)
			}
			return
		}
		if c == "" {
			return // the image root; collect() handles it
		}
		if err := fzCheckTarName(c); err != nil {
			t.Fatalf("cleanDest(%q) = %q: %v", d, c, err)
		}
		if strings.ContainsRune(c, '\\') && !strings.ContainsRune(d, '\\') {
			t.Fatalf("backslash appeared from nowhere: %q -> %q", d, c)
		}
		if again, err := cleanDest(c); err != nil || again != c {
			t.Fatalf("not idempotent: %q -> %q -> %q (%v)", d, c, again, err)
		}
		if path.Clean(c) != c {
			t.Fatalf("not canonical: %q", c)
		}
		// cleanImagePath (COPY --from) must agree with cleanDest on acceptance.
		c2, err2 := cleanImagePath(d)
		if (err2 == nil) != (err == nil) || (err == nil && c2 != c) {
			t.Fatalf("cleanDest/cleanImagePath disagree on %q: %q,%v vs %q,%v", d, c, err, c2, err2)
		}
	})
}

// FuzzTarWriterHostileNames builds real files with fuzzed names, a fuzzed
// destination and a fuzzed symlink target, runs AppendFiles and checks the tar
// that comes out: every name clean and below the cleaned destination, symlink
// targets byte-identical to the source, no canary bytes, and the build
// never reads through the symlink (the canary file is the symlink target).
func FuzzTarWriterHostileNames(f *testing.F) {
	for _, n := range []string{"plain", "new\nline", "with space", "..", ".hidden", "a\\b", "tab\t", "é", "é", "É", "\u202egpj.exe", strings.Repeat("n", 255), "\xff\xfe", "-rf", "CON", "a:b", "*", "[x]", ".wh.x", ".wh..wh..opq"} {
		f.Add(n, "/dst/", "../../../etc/passwd")
		f.Add(n, "/", "")
		f.Add(n, "x/y", "/etc/shadow")
		f.Add(n, "/a/b/../c", "t")
		f.Add(n, "\\\\unc\\share", "..")
	}
	f.Fuzz(func(t *testing.T, name, dest, target string) {
		if len(name) > 255 || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." || target == "" || strings.ContainsRune(target, 0) || len(target) > 4000 {
			t.Skip()
		}
		root := t.TempDir()
		src := filepath.Join(root, "src")
		if os.Mkdir(src, 0o755) != nil {
			t.Skip()
		}
		if err := os.WriteFile(filepath.Join(src, name), []byte("data"), 0o644); err != nil {
			t.Skip() // the host file system refuses this name
		}
		link := "ln-" + name
		if len(link) > 255 || os.Symlink(target, filepath.Join(src, link)) != nil {
			t.Skip()
		}
		// a symlink to the canary and a directory symlink that points outside
		if err := os.Symlink(fzCanaryFile(), filepath.Join(src, "to-canary")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Dir(fzCanaryFile()), filepath.Join(src, "to-canary-dir")); err != nil {
			t.Fatal(err)
		}
		for _, spec := range []FileSpec{{Src: src, Dest: dest}, {Src: filepath.Join(src, name), Dest: dest}} {
			img, err := AppendFiles(empty.Image, []FileSpec{spec}, AppendOptions{})
			if err != nil {
				if img != nil {
					t.Fatal("error with image")
				}
				continue
			}
			es, rerr := fzReadTop(img)
			Release(img)
			if rerr != nil {
				t.Fatalf("invalid tar produced: %v", rerr)
			}
			if err := fzCheckLayer(es, ""); err != nil {
				t.Fatalf("name %q dest %q: %v", name, dest, err)
			}
			cd, _ := cleanDest(dest)
			for _, e := range es {
				if cd != "" && !(strings.TrimSuffix(e.hdr.Name, "/") == cd || strings.HasPrefix(e.hdr.Name, cd+"/") || isAncestor(e.hdr.Name, cd)) {
					t.Fatalf("entry %q escapes destination %q (cleaned %q)", e.hdr.Name, dest, cd)
				}
				if e.hdr.Typeflag == tar.TypeSymlink && e.hdr.Name != "" && strings.HasSuffix(e.hdr.Name, link) && e.hdr.Linkname != target {
					t.Fatalf("symlink target changed: %q -> %q", target, e.hdr.Linkname)
				}
			}
		}
	})
}

// isAncestor: implicit parents of the destination are legal entries.
func isAncestor(entry, dest string) bool {
	return strings.HasPrefix(dest, strings.TrimSuffix(entry, "/")+"/")
}
