package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Adversarial tests for hostile LAYERS (base images and stage images are
// untrusted input) and hostile destination names. See docs/SECURITY-HARDENING.md.

// A layer entry name is an ancestor-per-key map insert: quadratic memory in the
// name length. Regression for finding S-4 (an 80 KB name allocated 1.6 GB in 5 s;
// 1 MB would need ~250 GB). Names beyond PATH_MAX must fail loudly and cheaply.
func TestSecurityHugeLayerNameFailsFast(t *testing.T) {
	name := strings.Repeat("a/", 40000) + "f" // 80 001 bytes
	img, err := fzImageOf([][]fzEnt{{{name: name, typ: tar.TypeReg}}})
	if err != nil {
		t.Fatal(err)
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	start := time.Now()
	_, err = NewView(img)
	runtime.ReadMemStats(&m1)
	if err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("want a loud 'longer than' error, got %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	if a := (m1.TotalAlloc - m0.TotalAlloc) >> 20; a > 64 {
		t.Errorf("allocated %d MB for one hostile name", a)
	}
	// a name at the limit still works
	ok := strings.Repeat("a/", maxLayerName/2-1) + "f"
	img, _ = fzImageOf([][]fzEnt{{{name: ok, typ: tar.TypeReg}}})
	if _, err := NewView(img); err != nil {
		t.Errorf("name of %d bytes must be accepted: %v", len(ok), err)
	}
}

// Zip-slip style names in a layer are refused when the layer is indexed
// (NewView), before anything is copied; the view holds only clean names.
func TestSecurityZipSlipLayerNames(t *testing.T) {
	for _, n := range []string{"../evil", "a/../../evil", "..", "a/..", "/../evil", "a/b/../../../evil", "x/../../../../../../etc/passwd", "a\x00b", "./../evil"} {
		img, err := fzImageOf([][]fzEnt{{{name: n, typ: tar.TypeReg}}})
		if err != nil {
			continue // the tar writer itself refuses (NUL)
		}
		if _, err := NewView(img); err == nil || !(strings.Contains(err.Error(), "'..'") || strings.Contains(err.Error(), "NUL")) {
			t.Errorf("name %q: want a '..'/NUL error, got %v", n, err)
		}
	}
	// hard link targets are checked the same way
	img, _ := fzImageOf([][]fzEnt{{{name: "f", typ: tar.TypeReg}, {name: "l", typ: tar.TypeLink, link: "../../etc/passwd"}}})
	if _, err := NewView(img); err == nil || !strings.Contains(err.Error(), "'..'") {
		t.Errorf("hard link target with '..': %v", err)
	}
	// absolute names are normalised INTO the view, not interpreted on the host
	img, _ = fzImageOf([][]fzEnt{{{name: "/etc/passwd", typ: tar.TypeReg, body: "x"}}})
	v, err := NewView(img)
	if err != nil || v.ents["etc/passwd"] == nil {
		t.Fatalf("absolute name: %v", err)
	}
	// backslashes are ordinary characters inside the view (no Windows semantics)
	img, _ = fzImageOf([][]fzEnt{{{name: `a\..\b`, typ: tar.TypeReg}}})
	if v, err = NewView(img); err != nil || v.ents[`a\..\b`] == nil {
		t.Errorf("backslash name: %v", err)
	}
}

// A symlink in a layer that points at a host file (absolute, or climbing out)
// is never followed on the host: lookup stays in the view, and the copy of the
// symlink itself carries the target string only. The canary content must not
// appear anywhere in the produced layer. (Also covers symlink loops.)
func TestSecurityLayerSymlinksNeverLeaveTheView(t *testing.T) {
	canary := fzCanaryFile()
	es := []fzEnt{
		{name: "abs", typ: tar.TypeSymlink, link: canary},
		{name: "up", typ: tar.TypeSymlink, link: "../../../../../../../../.." + canary},
		{name: "dir", typ: tar.TypeSymlink, link: filepath.Dir(canary)},
		{name: "loop1", typ: tar.TypeSymlink, link: "loop2"},
		{name: "loop2", typ: tar.TypeSymlink, link: "loop1"},
		{name: "self", typ: tar.TypeSymlink, link: "self"},
		{name: "d", typ: tar.TypeDir},
		{name: "d/in", typ: tar.TypeSymlink, link: canary},
		{name: "d/loop", typ: tar.TypeSymlink, link: "."},
		{name: "d/up", typ: tar.TypeSymlink, link: ".."},
	}
	img, err := fzImageOf([][]fzEnt{es})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewView(img)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"abs", "up", "dir/canary.txt", "dir", "loop1", "self", "up/" + strings.TrimPrefix(canary, "/")} {
		i2, err := AppendFrom(empty.Image, v, []FromSpec{{Src: src, Dest: "/out/"}}, FromOptions{})
		if err == nil {
			es, _ := fzReadTop(i2)
			Release(i2)
			t.Errorf("source %q must fail (the target does not exist inside the view); got entries %v", src, len(es))
		}
	}
	// a directory containing links is copied with the links verbatim, nothing followed, no loop
	i2, err := AppendFrom(empty.Image, v, []FromSpec{{Src: "/d", Dest: "/out"}}, FromOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer Release(i2)
	got, _ := fzReadTop(i2)
	if err := fzCheckLayer(got, ""); err != nil {
		t.Fatal(err)
	}
	var links int
	for _, e := range got {
		if e.hdr.Typeflag == tar.TypeSymlink {
			links++
		}
	}
	if links != 3 {
		t.Errorf("want the 3 symlinks copied as symlinks, got %d", links)
	}
	// the symlink budget: a chain longer than the hop limit fails instead of spinning
	chain := []fzEnt{{name: "l0", typ: tar.TypeReg, body: "end"}}
	for i := 1; i <= maxSymlinkHops+5; i++ {
		chain = append(chain, fzEnt{name: fmt.Sprintf("l%d", i), typ: tar.TypeSymlink, link: fmt.Sprintf("l%d", i-1)})
	}
	img, _ = fzImageOf([][]fzEnt{chain})
	v, err = NewView(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.lookup(fmt.Sprintf("/l%d", maxSymlinkHops+5)); err == nil || !strings.Contains(err.Error(), "too many levels") {
		t.Errorf("long symlink chain: %v", err)
	}
}

// layerFromTar wraps raw (possibly malformed) tar bytes into a layer.
func layerFromTar(t *testing.T, data []byte, gz bool) v1.Layer {
	t.Helper()
	if gz {
		var b bytes.Buffer
		w, _ := gzip.NewWriterLevel(&b, gzip.BestSpeed)
		w.Write(data)
		w.Close()
		data = b.Bytes()
	}
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		tarball.WithMediaType(types.DockerLayer))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func imageOfLayers(t *testing.T, ls ...v1.Layer) v1.Image {
	t.Helper()
	img, err := mutate.AppendLayers(empty.Image, ls...)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// Tar bombs: a header that claims a huge size with no data behind it ("sparse
// like" sizes), truncated archives and garbage must give errors, never a hang,
// a panic or a big allocation.
func TestSecurityTarBombsFailLoudly(t *testing.T) {
	hdrOnly := func(h tar.Header) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		tw.WriteHeader(&h)
		// no body, no Close: the archive ends inside the entry
		return b.Bytes()
	}
	cases := map[string][]byte{
		"1 TiB claimed, no data": hdrOnly(tar.Header{Name: "big", Typeflag: tar.TypeReg, Size: 1 << 40, Mode: 0o644}),
		"max int64 claimed":      hdrOnly(tar.Header{Name: "huge", Typeflag: tar.TypeReg, Size: 1<<63 - 1, Mode: 0o644}),
		"garbage":                bytes.Repeat([]byte{0xff}, 4096),
		"truncated header":       hdrOnly(tar.Header{Name: "x", Typeflag: tar.TypeReg, Mode: 0o644})[:300],
	}
	for name, data := range cases {
		for _, gz := range []bool{false, true} {
			var m0, m1 runtime.MemStats
			runtime.ReadMemStats(&m0)
			start := time.Now()
			_, err := NewView(imageOfLayers(t, layerFromTar(t, data, gz)))
			runtime.ReadMemStats(&m1)
			// NewView may legitimately accept an archive whose first entry is complete; what matters is: no hang, no memory blow-up
			_ = err
			if time.Since(start) > 5*time.Second || (m1.TotalAlloc-m0.TotalAlloc)>>20 > 64 {
				t.Errorf("%s (gz=%v): %v, %d MB", name, gz, time.Since(start), (m1.TotalAlloc-m0.TotalAlloc)>>20)
			}
			if name != "garbage" && err == nil {
				t.Errorf("%s (gz=%v): expected an error", name, gz)
			}
			ls, _ := imageOfLayers(t, layerFromTar(t, data, gz)).Layers()
			want := map[string]baseState{"x": stAbsent}
			_ = scanBase(ls, want) // must not panic or hang either
		}
	}
}

// A very large entry count (header-only entries) is indexed in time and memory
// proportional to the count; there is NO limit (residual risk R-2, documented).
// The test pins that it completes and that the view is exactly the entries.
func TestSecurityManyEntriesAreIndexed(t *testing.T) {
	n := 50000
	if testing.Short() {
		n = 5000
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for i := 0; i < n; i++ {
		tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("d%d/f%d", i%100, i), Typeflag: tar.TypeReg, Mode: 0o644})
	}
	tw.Close()
	start := time.Now()
	v, err := NewView(imageOfLayers(t, layerFromTar(t, b.Bytes(), true)))
	if err != nil {
		t.Fatal(err)
	}
	if len(v.ents) != n+100+1 {
		t.Errorf("view has %d entries, want %d", len(v.ents), n+101)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("indexing %d entries took %v", n, d)
	}
}

// A big decompressed file costs time but no memory: the body is skipped, not buffered.
func TestSecurityLargeBodyIsStreamedNotBuffered(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	const size = 256 << 20
	pr, pw := io.Pipe()
	go func() {
		gz, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "zeros", Typeflag: tar.TypeReg, Size: size, Mode: 0o644})
		z := make([]byte, 1<<20)
		for i := 0; i < size>>20; i++ {
			tw.Write(z)
		}
		tw.Close()
		gz.Close()
		pw.Close()
	}()
	data, _ := io.ReadAll(pr) // ~256 KB compressed
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }, tarball.WithMediaType(types.DockerLayer))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewView(imageOfLayers(t, l)); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&m1)
	if a := (m1.TotalAlloc - m0.TotalAlloc) >> 20; a > 64 {
		t.Errorf("indexing a %d MiB body allocated %d MB", size>>20, a)
	}
}

// Devices and FIFOs are only an error when selected (docs/language.md). (A GNU sparse
// entry, typeflag 'S', is NOT lazy: Go's tar reader rejects it while the layer is
// indexed, so the whole stage fails loudly; noted in docs/SECURITY-HARDENING.md.)
func TestSecurityDevicesAndSparseOnlyFailWhenSelected(t *testing.T) {
	img, _ := fzImageOf([][]fzEnt{{{name: "ok", typ: tar.TypeReg, body: "x"}, {name: "dev", typ: tar.TypeChar}, {name: "pipe", typ: tar.TypeFifo}}})
	v, err := NewView(img)
	if err != nil {
		t.Fatal(err)
	}
	if i2, err := AppendFrom(empty.Image, v, []FromSpec{{Src: "/ok", Dest: "/ok"}}, FromOptions{}); err != nil {
		t.Fatal(err)
	} else {
		Release(i2)
	}
	for _, s := range []string{"/dev", "/pipe", "/"} {
		if i2, err := AppendFrom(empty.Image, v, []FromSpec{{Src: s, Dest: "/o"}}, FromOptions{}); err == nil {
			Release(i2)
			t.Errorf("%s must fail loudly", s)
		}
	}
}

// Destinations that try to leave the layer root. Every spelling must be refused
// by AppendFiles/AppendFrom or produce only clean names below the root.
func TestSecurityHostileDestinations(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	os.WriteFile(f, []byte("x"), 0o644)
	for _, d := range []string{"../x", "/../x", "a/../../x", "..\\x", "a\\..\\..\\x", "/a/b/../../../x", "x\x00y", "", "a/..", ".."} {
		img, err := AppendFiles(empty.Image, []FileSpec{{Src: f, Dest: d}}, AppendOptions{})
		if err == nil {
			es, _ := fzReadTop(img)
			Release(img)
			t.Errorf("dest %q accepted: %v", d, names(es))
		}
	}
	// accepted spellings produce clean names only
	for _, d := range []string{"/", "x", "/x/", "//x//y", "/./x", "x/./y/"} {
		img, err := AppendFiles(empty.Image, []FileSpec{{Src: f, Dest: d}}, AppendOptions{})
		if err != nil {
			continue
		}
		es, _ := fzReadTop(img)
		Release(img)
		if err := fzCheckLayer(es, ""); err != nil {
			t.Errorf("dest %q: %v", d, err)
		}
	}
	// COPY --from destinations
	src, _ := fzImageOf([][]fzEnt{{{name: "a", typ: tar.TypeReg, body: "x"}}})
	v, _ := NewView(src)
	for _, d := range []string{"../x", "/../x", "a/../../x", "..\\x", "x\x00y"} {
		if img, err := AppendFrom(empty.Image, v, []FromSpec{{Src: "/a", Dest: d}}, FromOptions{}); err == nil {
			Release(img)
			t.Errorf("--from dest %q accepted", d)
		}
	}
}

// Names that look like whiteouts or AUFS metadata in a SOURCE stage are never copied as such.
func TestSecurityCopyFromNeverEmitsWhiteoutNames(t *testing.T) {
	src, _ := fzImageOf([][]fzEnt{{{name: "d", typ: tar.TypeDir}, {name: "d/keep", typ: tar.TypeReg, body: "k"}, {name: "d/.wh..wh.plnk", typ: tar.TypeDir}}})
	v, err := NewView(src)
	if err != nil {
		t.Fatal(err)
	}
	img, err := AppendFrom(empty.Image, v, []FromSpec{{Src: "/d", Dest: "/o"}}, FromOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer Release(img)
	es, _ := fzReadTop(img)
	for _, e := range es {
		if strings.Contains(e.hdr.Name, ".wh.") {
			t.Errorf("whiteout-like entry emitted: %q", e.hdr.Name)
		}
	}
}
