package image

import (
	"archive/tar"
	"path"
	"strings"
	"testing"
)

// scanModel is an independent, deliberately naive model of the OCI layer
// application rules, restricted to what scanLayers answers: for a path, is the
// EXPLICIT entry that survives all layers a directory, something else, or absent.
// Within one layer the LAST entry of a name wins and whiteouts/opaque markers
// act on lower layers only.
func scanModel(layers [][]fzEnt) map[string]baseState {
	cur := map[string]baseState{}
	for _, l := range layers {
		whole, below := map[string]bool{}, map[string]bool{}
		local := map[string]baseState{}
		for _, e := range l {
			n := strings.Trim(path.Clean("/"+e.name), "/")
			dir, b := path.Dir(n), path.Base(n)
			if dir == "." {
				dir = ""
			}
			switch {
			case b == ".wh..wh..opq":
				below[dir] = true
			case strings.HasPrefix(b, ".wh."):
				whole[path.Join(dir, b[4:])] = true
			default:
				if e.typ == tar.TypeDir {
					local[n] = stDir
				} else {
					local[n] = stOther
				}
			}
		}
		for p := range cur {
			for w := range whole {
				if p == w || strings.HasPrefix(p, w+"/") {
					delete(cur, p)
				}
			}
			for o := range below {
				if o == "" || strings.HasPrefix(p, o+"/") {
					delete(cur, p)
				}
			}
		}
		for p, s := range local {
			cur[p] = s
		}
	}
	return cur
}

// FuzzScanLayers checks base inspection (modes.go scanBase/scanLayers) against
// the model above for any entry order, including a whiteout before or after the
// recreation of the same name in one layer.
func FuzzScanLayers(f *testing.F) {
	f.Add([]byte{2, 3, 1, 0, 1, 0, 4, 0, 2, 0, 1, 4, 4, 0, 1, 5})
	f.Add([]byte{1, 4, 4, 1, 1, 1, 1, 0, 1, 1, 1}) // whiteout then recreate
	f.Add([]byte{1, 4, 1, 1, 1, 1, 4, 1, 1, 1})    // recreate then whiteout
	f.Add([]byte{2, 2, 5, 1, 1, 1, 1, 1, 0, 2, 1}) // opaque
	f.Add([]byte{1, 4, 1, 1, 1, 1, 0, 1, 1, 1, 1}) // dir then file, same name
	f.Add([]byte{1, 4, 0, 1, 1, 1, 1, 1, 1, 1, 1}) // file then dir, same name
	probe := append(append([]string{}, fzNames...), "x", "a/b/c/d")
	f.Fuzz(func(t *testing.T, data []byte) {
		layers := fzDecode(data, false)
		for li, l := range layers { // hardlinks are irrelevant here and a link needs a target name
			seen := map[string]bool{}
			var keep []fzEnt
			for _, e := range l {
				if e.typ == tar.TypeLink {
					e.typ = tar.TypeSymlink
				}
				// Two entries with the same name in ONE layer are a known finding (S-2, see
				// TestKnownFindingScanDuplicateNameFirstWins): scanLayers lets the first win, the OCI rule
				// (and View.indexLayer) lets the last win. Keep the fuzz target green on the rest.
				c := strings.Trim(path.Clean("/"+e.name), "/")
				if !strings.HasPrefix(path.Base(c), ".wh.") {
					if seen[c] {
						continue
					}
					seen[c] = true
				}
				keep = append(keep, e)
			}
			layers[li] = keep
		}
		img, err := fzImageOf(layers)
		if err != nil {
			t.Skip()
		}
		ls, err := img.Layers()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]baseState{}
		for _, p := range probe {
			if c := strings.Trim(path.Clean("/"+p), "/"); c != "" {
				want[c] = stAbsent
			}
		}
		if err := scanBase(ls, want); err != nil {
			t.Fatalf("scanBase: %v", err)
		}
		model := scanModel(layers)
		for p, got := range want {
			if exp := model[p]; got != exp { // missing key == stAbsent
				t.Fatalf("path %q: scanBase says %d, model says %d\nlayers: %+v", p, got, exp, layers)
			}
		}
	})
}

// TestKnownFindingScanDuplicateNameFirstWins pins a CURRENT, WRONG behaviour
// (finding S-2 in docs/SECURITY-HARDENING.md): when one layer holds the same
// name twice, scanLayers decides on the FIRST entry and ignores the later one,
// but tar extraction (and View.indexLayer) let the LAST entry win. Effect: with
// --inspect-base a directory can be judged "file" or the reverse, so a directory
// entry is wrongly emitted or wrongly refused. When scanLayers is fixed, invert
// the two expectations below.
func TestKnownFindingScanDuplicateNameFirstWins(t *testing.T) {
	img, err := fzImageOf([][]fzEnt{{
		{name: "a/b", typ: tar.TypeDir, mode: 0o755},
		{name: "a/b", typ: tar.TypeReg, mode: 0o644},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := img.Layers()
	want := map[string]baseState{"a/b": stAbsent}
	if err := scanBase(ls, want); err != nil {
		t.Fatal(err)
	}
	if got := scanModel([][]fzEnt{{{name: "a/b", typ: tar.TypeDir}, {name: "a/b", typ: tar.TypeReg}}})["a/b"]; got != stOther {
		t.Fatalf("model must say file (last wins), got %d", got)
	}
	if want["a/b"] != stDir {
		t.Fatalf("finding S-2 appears FIXED (scanBase now says %d): invert this test and update docs/SECURITY-HARDENING.md", want["a/b"])
	}
}
