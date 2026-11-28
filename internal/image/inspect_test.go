package image

import (
	"archive/tar"
	"io"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// countLayer counts how often a layer's content is opened.
type countLayer struct {
	v1.Layer
	n *int
}

func (c countLayer) Uncompressed() (io.ReadCloser, error) {
	*c.n++
	return c.Layer.Uncompressed()
}

func countedBase(t *testing.T, layers ...[]bf) (v1.Image, []*int) {
	t.Helper()
	img := v1.Image(empty.Image)
	var counts []*int
	for _, l := range layers {
		n := new(int)
		counts = append(counts, n)
		var err error
		if img, err = mutate.AppendLayers(img, countLayer{layerOf(t, types.DockerLayer, l), n}); err != nil {
			t.Fatal(err)
		}
	}
	return img, counts
}

func scan(t *testing.T, img v1.Image, paths ...string) map[string]baseState {
	t.Helper()
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]baseState{}
	for _, p := range paths {
		want[p] = stAbsent
	}
	if err := scanBase(ls, want); err != nil {
		t.Fatal(err)
	}
	return want
}

// A directory deleted by a whiteout and recreated by a higher layer exists; the
// plain whiteout without recreation leaves it absent; an opaque directory hides
// children of lower layers but not itself.
func TestScanBaseWhiteoutRecreate(t *testing.T) {
	img, _ := countedBase(t,
		[]bf{{name: "d/", typ: tar.TypeDir}, {name: "d/old", mode: 0o644}, {name: "e/", typ: tar.TypeDir}, {name: "o/", typ: tar.TypeDir}, {name: "o/x/", typ: tar.TypeDir}},
		[]bf{{name: ".wh.d"}, {name: ".wh.e"}, {name: "o/.wh..wh..opq"}},
		[]bf{{name: "d/", typ: tar.TypeDir}},
	)
	got := scan(t, img, "d", "d/old", "e", "o", "o/x")
	if got["d"] != stDir {
		t.Errorf("d was recreated above the whiteout: %v", got["d"])
	}
	if got["d/old"] != stAbsent {
		t.Errorf("d/old was deleted with d: %v", got["d/old"])
	}
	if got["e"] != stAbsent {
		t.Errorf("e is whited out: %v", got["e"])
	}
	if got["o"] != stDir || got["o/x"] != stAbsent {
		t.Errorf("opaque o/: o=%v o/x=%v", got["o"], got["o/x"])
	}
}

// Layers are read top-down and reading stops when every path is decided; a
// second identical question is answered from the memo without reading again.
func TestScanBaseEarlyExitAndMemo(t *testing.T) {
	img, n := countedBase(t,
		[]bf{{name: "lower/", typ: tar.TypeDir}, {name: "mid/", typ: tar.TypeDir}},
		[]bf{{name: "unrelated/", typ: tar.TypeDir}},
		[]bf{{name: "top/", typ: tar.TypeDir}, {name: "top/f"}},
	)
	got := scan(t, img, "top", "top/f")
	if got["top"] != stDir || got["top/f"] != stOther {
		t.Fatalf("got %v", got)
	}
	if *n[0] != 0 || *n[1] != 0 || *n[2] != 1 {
		t.Errorf("reads per layer (bottom..top) %d %d %d: only the top layer may be read", *n[0], *n[1], *n[2])
	}
	got = scan(t, img, "lower", "nowhere")
	if got["lower"] != stDir || got["nowhere"] != stAbsent {
		t.Fatalf("got %v", got)
	}
	if *n[0] != 1 || *n[1] != 1 || *n[2] != 2 {
		t.Errorf("an absent path needs the whole base once: %d %d %d", *n[0], *n[1], *n[2])
	}
	again := scan(t, img, "lower", "nowhere")
	if again["lower"] != stDir || again["nowhere"] != stAbsent {
		t.Fatalf("memo answer differs: %v", again)
	}
	if *n[0] != 1 || *n[1] != 1 || *n[2] != 2 {
		t.Errorf("the repeated question must not read layers again: %d %d %d", *n[0], *n[1], *n[2])
	}
}

// Layers appended by this process are local; answers must combine them with the
// original layers (a local whiteout hides an original directory).
func TestScanBaseLocalLayersOnTop(t *testing.T) {
	base, _ := countedBase(t, []bf{{name: "keep/", typ: tar.TypeDir}, {name: "drop/", typ: tar.TypeDir}})
	f := oneFile(t)
	img, err := appendT(t, base, []FileSpec{{Src: f, Dest: "/new/f"}}, AppendOptions{InspectBase: true})
	if err != nil {
		t.Fatal(err)
	}
	got := scan(t, img, "keep", "drop", "new", "new/f")
	if got["keep"] != stDir || got["drop"] != stDir || got["new"] != stDir || got["new/f"] != stOther {
		t.Errorf("got %v", got)
	}
}

func TestAppendFromInspectBase(t *testing.T) {
	src := cfImage(t, []cfEnt{
		{name: "app/", typ: tar.TypeDir, mode: 0o700, uid: 5},
		{name: "app/conf/", typ: tar.TypeDir},
		{name: "app/conf/a", body: "a"},
	})
	base := baseOf(t, false,
		[]bf{{name: "opt/", typ: tar.TypeDir, mode: 0o1777}, {name: "usr/", typ: tar.TypeDir, mode: 0o755}, {name: "usr/local/", typ: tar.TypeDir, mode: 0o755}, {name: "afile"}})
	run := func(specs []FromSpec, inspect bool) ([]cfOut, error) {
		v, err := NewView(src)
		if err != nil {
			t.Fatal(err)
		}
		img, err := AppendFrom(base, v, specs, FromOptions{InspectBase: inspect})
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { Release(img) })
		return cfTop(t, img), nil
	}
	// new destination below an existing parent: dest dir emitted (source mode), existing /opt untouched
	got, err := run([]FromSpec{{Src: "/app", Dest: "/opt/app"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfNames(got) != "opt/app/ opt/app/conf/ opt/app/conf/a" {
		t.Errorf("inspect: %s", cfNames(got))
	}
	if e := cfGet(got, "opt/app/"); e == nil || e.hdr.Mode != 0o755 || e.hdr.Uid != 5 {
		t.Errorf("created dest dir is 0755 (D-027), source owner kept: %+v", e)
	}
	// missing parents are added root:root 0755, existing ones are not
	got, err = run([]FromSpec{{Src: "/app/conf/a", Dest: "/usr/local/share/x/a"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfNames(got) != "usr/local/share/ usr/local/share/x/ usr/local/share/x/a" {
		t.Errorf("parents: %s", cfNames(got))
	}
	// the destination directory exists in the base: its metadata is left alone
	got, err = run([]FromSpec{{Src: "/app", Dest: "/usr/local"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfNames(got) != "usr/local/conf/ usr/local/conf/a" {
		t.Errorf("existing dest dir: %s", cfNames(got))
	}
	// without inspection nothing about the base is assumed
	got, err = run([]FromSpec{{Src: "/app", Dest: "/opt/app"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if cfNames(got) != "opt/app/conf/ opt/app/conf/a" {
		t.Errorf("no inspect: %s", cfNames(got))
	}
	// conflicts fail loudly
	if _, err := run([]FromSpec{{Src: "/app/conf/a", Dest: "/afile/x"}}, true); err == nil {
		t.Error("below a base file must fail")
	}
	if _, err := run([]FromSpec{{Src: "/app/conf/a", Dest: "/opt"}}, true); err == nil {
		t.Error("a file named like a base directory must fail")
	}
}

func TestScratchConfigIsDockerLike(t *testing.T) {
	img, err := Open("scratch", RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	if cf.OS != "linux" || cf.Architecture != "amd64" || cf.Config.WorkingDir != "/" ||
		len(cf.Config.Env) != 1 || cf.Config.Env[0] != "PATH="+DefaultPath {
		t.Errorf("default scratch config: %+v", cf)
	}
	img, err = Open("scratch", RemoteOptions{Platform: "linux/arm64/v8"})
	if err != nil {
		t.Fatal(err)
	}
	cf, _ = img.ConfigFile()
	if cf.OS != "linux" || cf.Architecture != "arm64" || cf.Variant != "v8" {
		t.Errorf("platform: %+v", cf)
	}
	if _, err := Open("scratch", RemoteOptions{Platform: "a/b/c/d/e"}); err == nil {
		t.Error("bad platform must fail")
	}
	// deterministic: the same inputs give the same config digest
	a, _ := Open("scratch", RemoteOptions{})
	b, _ := Open("scratch", RemoteOptions{})
	da, _ := a.ConfigName()
	db, _ := b.ConfigName()
	if da != db {
		t.Error("scratch config digest must be stable")
	}
}

// Whiteouts hide lower layers only; entries of the same layer win whatever the
// order of the tar entries (a layer may list .wh.d before or after the new d/).
func TestScanBaseSameLayerWhiteoutOrders(t *testing.T) {
	lower := []bf{{name: "d/", typ: tar.TypeDir}, {name: "d/old", mode: 0o644}, {name: "f", mode: 0o644}, {name: "w/", typ: tar.TypeDir}, {name: "o/", typ: tar.TypeDir}, {name: "o/x/", typ: tar.TypeDir}}
	cases := []struct {
		name  string
		upper []bf
		want  map[string]baseState
	}{
		{"whiteout before recreated dir", []bf{{name: ".wh.d"}, {name: "d/", typ: tar.TypeDir}}, map[string]baseState{"d": stDir, "d/old": stAbsent}},
		{"whiteout after recreated dir", []bf{{name: "d/", typ: tar.TypeDir}, {name: ".wh.d"}}, map[string]baseState{"d": stDir, "d/old": stAbsent}},
		{"whiteout before recreated file", []bf{{name: ".wh.f"}, {name: "f", mode: 0o600}}, map[string]baseState{"f": stOther}},
		{"whiteout after recreated file", []bf{{name: "f", mode: 0o600}, {name: ".wh.f"}}, map[string]baseState{"f": stOther}},
		{"file replaces dir", []bf{{name: ".wh.d"}, {name: "d", mode: 0o644}}, map[string]baseState{"d": stOther, "d/old": stAbsent}},
		{"whiteout and opaque in one layer", []bf{{name: ".wh.w"}, {name: "o/.wh..wh..opq"}, {name: "o/", typ: tar.TypeDir}},
			map[string]baseState{"w": stAbsent, "o": stDir, "o/x": stAbsent}},
		{"opaque before dir entry", []bf{{name: "o/.wh..wh..opq"}, {name: "o/", typ: tar.TypeDir}, {name: "o/n/", typ: tar.TypeDir}},
			map[string]baseState{"o": stDir, "o/n": stDir, "o/x": stAbsent}},
	}
	for _, c := range cases {
		img, _ := countedBase(t, lower, c.upper)
		var paths []string
		for p := range c.want {
			paths = append(paths, p)
		}
		got := scan(t, img, paths...)
		for p, w := range c.want {
			if got[p] != w {
				t.Errorf("%s: %s = %v, want %v", c.name, p, got[p], w)
			}
		}
	}
}
