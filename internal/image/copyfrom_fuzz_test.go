package image

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
)

// FuzzCopyFromMerge feeds random (and hostile) layer stacks to NewView and
// AppendFrom. Invariants, for every input:
//   - no panic, no hang (the fuzz engine kills inputs that run > 10 s);
//   - every name kept in the View is clean (no "..", no leading "/", no NUL, no empty segment);
//   - every produced layer passes fzCheckLayer: clean names, all below the
//     requested destination, hard links point at an earlier regular file,
//     no canary bytes (a symlink/hardlink in a hostile layer pointing at a
//     host file must never cause that file to be read);
//   - the spool directory (cf-copyfrom-*) is gone afterwards and the number of
//     entries is bounded by the view size plus ancestors of the destination;
//   - an unsuccessful call returns an error, never a partial image.
func FuzzCopyFromMerge(f *testing.F) {
	f.Add([]byte{3, 1, 1, 0, 1, 0, 2, 0, 2, 8, 0, 4, 1, 5, 0, 4}, uint8(0), uint8(0))
	f.Add([]byte{2, 4, 1, 0, 5, 0, 8, 0, 2, 4, 0, 0, 1, 1, 0, 1}, uint8(1), uint8(1))
	f.Add([]byte{1, 3, 2, 2, 5, 3, 2, 6}, uint8(2), uint8(2))                                                       // symlink loop shape
	f.Add([]byte{1, 4, 8, 0, 3, 1, 0, 3, 9, 3, 0, 0, 8, 1, 0, 0, 3, 5, 1, 6, 3, 2, 3, 4, 3, 1}, uint8(0), uint8(3)) // hardlinks
	f.Add([]byte{1, 6, 2, 0, 5, 16, 2, 1, 5, 16, 2, 2, 5, 16}, uint8(3), uint8(0))
	srcs := []string{"/", ".", "a", "/a/", "a/b/c", "b", "d/e/f", "..", "a/..", "/../../a", "a/b/../c", "nope", "x y", "a//b", "c/"}
	dests := []string{"/x/", "/", "x", "/x/y/z", "a/b", "/a", "d/e/"}
	f.Fuzz(func(t *testing.T, data []byte, si, di uint8) {
		layers := fzDecode(data, true)
		src, err := fzImageOf(layers)
		if err != nil {
			t.Skip("tar writer refuses the entry")
		}
		v, err := NewView(src)
		if err != nil {
			return // a loud error is the correct answer to a hostile layer
		}
		for n, e := range v.ents {
			if n != e.name {
				t.Fatalf("index key %q != entry name %q", n, e.name)
			}
			if n != "" {
				if err := fzCheckTarName(n); err != nil {
					t.Fatalf("view holds an unclean name: %v", err)
				}
			}
		}
		spec := FromSpec{Src: srcs[int(si)%len(srcs)], Dest: dests[int(di)%len(dests)], IntoDir: di&0x80 != 0}
		for _, opts := range []FromOptions{{}, {Owner: &[2]int{1, 2}}} {
			for _, base := range []bool{false, true} {
				b := empty.Image
				bi := b
				if base {
					bi, err = fzImageOf([][]fzEnt{{{name: "etc", typ: tar.TypeDir, mode: 0o755}}})
					if err != nil {
						t.Fatal(err)
					}
				}
				img, err := AppendFrom(bi, v, []FromSpec{spec}, opts)
				if err != nil {
					if img != nil {
						t.Fatal("error with non-nil image")
					}
					continue
				}
				es, rerr := fzReadTop(img)
				Release(img)
				if rerr != nil {
					t.Fatalf("produced layer is not a valid tar: %v", rerr)
				}
				if len(es) > len(v.ents)+16 {
					t.Fatalf("%d output entries from a view of %d", len(es), len(v.ents))
				}
				if err := fzCheckLayer(es, ""); err != nil {
					t.Fatalf("spec %+v layers %+v: %v", spec, layers, err)
				}
			}
		}
		if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "cf-copyfrom-*")); len(left) > 0 {
			t.Fatalf("spool dir left behind: %v", left)
		}
		_ = strings.TrimSpace
	})
}
