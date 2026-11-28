package image

import (
	"archive/tar"
	"strconv"
	"testing"
)

// BenchmarkInspectBase measures the cost of the base inspection (D-025) on a
// generated 30-layer base with 2000 entries per layer: "Top" is decided in the
// last layer, "Absent" is the worst case (the whole base is read), "Memo" asks
// the worst-case question again.
func BenchmarkInspectBase(b *testing.B) {
	t := &testing.T{}
	var layers [][]bf
	for l := 0; l < 30; l++ {
		var fs []bf
		for i := 0; i < 2000; i++ {
			fs = append(fs, bf{name: "l" + strconv.Itoa(l) + "/d" + strconv.Itoa(i%50) + "/f" + strconv.Itoa(i), mode: 0o644})
		}
		fs = append(fs, bf{name: "top" + strconv.Itoa(l) + "/", typ: tar.TypeDir})
		layers = append(layers, fs)
	}
	img := baseOf(t, false, layers...)
	ls, err := img.Layers()
	if err != nil {
		b.Fatal(err)
	}
	run := func(name, path string, reset bool) {
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if reset {
					scanMemo.Lock()
					scanMemo.m = map[string]map[string]baseState{}
					scanMemo.Unlock()
				}
				want := map[string]baseState{path: stAbsent}
				if err := scanBase(ls, want); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	run("Top", "top29", true)
	run("Absent", "nowhere/at/all", true)
	run("Memo", "nowhere/at/all", false)
}
