package image

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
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

type bf struct {
	name string
	typ  byte
	mode int64
	link string
}

// layerOf builds one gzip layer from header-only entries (regular files are empty).
func layerOf(t *testing.T, mt types.MediaType, files []bf) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		if f.typ == 0 {
			f.typ = tar.TypeReg
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Typeflag: f.typ, Mode: f.mode, Linkname: f.link}); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil },
		tarball.WithMediaType(mt))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func baseOf(t *testing.T, oci bool, layers ...[]bf) v1.Image {
	t.Helper()
	img := v1.Image(empty.Image)
	lt := types.DockerLayer
	if oci {
		img = mutate.MediaType(img, types.OCIManifestSchema1)
		img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
		lt = types.OCILayer
	}
	for _, l := range layers {
		var err error
		if img, err = mutate.AppendLayers(img, layerOf(t, lt, l)); err != nil {
			t.Fatal(err)
		}
	}
	return img
}

func oneFile(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "f")
	writeFile(t, src, "x", 0o644)
	return src
}

// rawModeField returns the 8-byte mode field of the tar header of name in the
// uncompressed top layer: the bytes that end up in the diffID.
func rawModeField(t *testing.T, img v1.Image, name string) string {
	t.Helper()
	ls, _ := img.Layers()
	rc, err := ls[len(ls)-1].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	raw, _ := io.ReadAll(rc)
	for off := 0; off+512 <= len(raw); {
		hdr := raw[off : off+512]
		n := string(bytes.TrimRight(hdr[:100], "\x00"))
		if n == name {
			return string(hdr[100:108])
		}
		var size int64
		for _, c := range bytes.Trim(hdr[124:136], "\x00 ") {
			size = size*8 + int64(c-'0')
		}
		off += 512 + int((size+511)/512)*512
	}
	t.Fatalf("entry %q not found", name)
	return ""
}

func TestSpecialAndZeroModesInTarHeaders(t *testing.T) {
	f := oneFile(t)
	for _, tc := range []struct {
		mode fs.FileMode
		raw  string
		oct  int64
	}{
		{fs.ModeSetuid | 0o755, "0004755\x00", 0o4755},
		{fs.ModeSetgid | 0o755, "0002755\x00", 0o2755},
		{fs.ModeSticky | 0o777, "0001777\x00", 0o1777},
		{fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky | 0o777, "0007777\x00", 0o7777},
		{0, "0000000\x00", 0},
	} {
		img, err := appendT(t, empty.Image, []FileSpec{{Src: f, Dest: "/f", Mode: tc.mode, ModeSet: true}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := rawModeField(t, img, "f"); got != tc.raw {
			t.Errorf("mode %v: header bytes %q, want %q", tc.mode, got, tc.raw)
		}
		if e := find(lastLayer(t, img), "f"); e == nil || e.hdr.Mode != tc.oct {
			t.Errorf("mode %v: parsed %+v", tc.mode, e)
		}
	}
	// Mode 0 without ModeSet keeps meaning "unset": the source mode is preserved.
	img, _ := appendT(t, empty.Image, []FileSpec{{Src: f, Dest: "/f"}}, AppendOptions{})
	if e := find(lastLayer(t, img), "f"); e.hdr.Mode != 0o644 {
		t.Errorf("unset Mode must preserve source, got %o", e.hdr.Mode)
	}
	// directories: DirModeSet with special bits and 000
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "d", "g"), "g", 0o644)
	img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/t", DirMode: fs.ModeSticky | 0o777, DirModeSet: true}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := rawModeField(t, img, "t/d/"); got != "0001777\x00" {
		t.Errorf("dir sticky header %q", got)
	}
	img, _ = appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/t", DirModeSet: true}}, AppendOptions{})
	if got := rawModeField(t, img, "t/d/"); got != "0000000\x00" {
		t.Errorf("dir 000 header %q", got)
	}
}

func TestParseChmod(t *testing.T) {
	ok := map[string]fs.FileMode{
		"0": 0, "000": 0, "644": 0o644, "0755": 0o755, "4755": fs.ModeSetuid | 0o755, "2755": fs.ModeSetgid | 0o755,
		"1777": fs.ModeSticky | 0o777, "7777": fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky | 0o777,
	}
	for in, want := range ok {
		if got, err := ParseChmod(in); err != nil || got != want {
			t.Errorf("ParseChmod(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "u+x", "a=rx", "g-w", "8", "10000", "0o7", "-1", "0x1", "+x"} {
		if _, err := ParseChmod(in); err == nil {
			t.Errorf("ParseChmod(%q) must fail", in)
		}
	}
}

func TestSourceModesPreservedByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source mode bits are synthetic on Windows (D-021)")
	}
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "secret"), "s", 0o600)
	writeFile(t, filepath.Join(src, "ro"), "r", 0o400)
	writeFile(t, filepath.Join(src, "exe"), "e", 0o750)
	writeFile(t, filepath.Join(src, "plain"), "p", 0o664)
	os.Chmod(filepath.Join(src, "plain"), 0o664) // umask-proof
	os.Chmod(filepath.Join(src, "exe"), 0o750)
	if err := os.MkdirAll(filepath.Join(src, "priv"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(src, "priv"), 0o700)
	writeFile(t, filepath.Join(src, "priv", "k"), "k", 0o640)
	check := func(img v1.Image, want map[string]int64) {
		t.Helper()
		es := lastLayer(t, img)
		for n, m := range want {
			if e := find(es, n); e == nil || e.hdr.Mode != m {
				t.Errorf("%s: %+v, want %o", n, e, m)
			}
		}
	}
	img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/a"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	check(img, map[string]int64{"a/secret": 0o600, "a/ro": 0o400, "a/exe": 0o750, "a/plain": 0o664, "a/priv/": 0o700, "a/priv/k": 0o640})
	img, err = appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/a"}}, AppendOptions{NormalizeModes: true})
	if err != nil {
		t.Fatal(err)
	}
	check(img, map[string]int64{"a/secret": 0o644, "a/ro": 0o644, "a/exe": 0o755, "a/plain": 0o644, "a/priv/": 0o755, "a/priv/k": 0o644, "a/": 0o755})
}

func TestParentDirsScratchEmitsNonEmptyBaseDoesNot(t *testing.T) {
	f := oneFile(t)
	spec := []FileSpec{{Src: f, Dest: "/tmp/deep/f"}}
	img, err := appendT(t, empty.Image, spec, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es := lastLayer(t, img)
	for _, n := range []string{"tmp/", "tmp/deep/"} {
		if e := find(es, n); e == nil || e.hdr.Mode != 0o755 || e.hdr.Uid != 0 || e.hdr.Gid != 0 {
			t.Errorf("scratch: %s = %+v", n, e)
		}
	}
	base := baseOf(t, false, []bf{{name: "tmp/", typ: tar.TypeDir, mode: 0o1777}})
	img, err = appendT(t, base, spec, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es = lastLayer(t, img)
	if len(es) != 1 || es[0].hdr.Name != "tmp/deep/f" {
		t.Errorf("non-empty base without InspectBase must emit only the file, got %v", names(es))
	}
}

func TestDestRootDirOnlyWhenExplicit(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "x", 0o644)
	base := baseOf(t, false, []bf{{name: "etc/", typ: tar.TypeDir, mode: 0o755}})
	img, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/etc"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if es := lastLayer(t, img); find(es, "etc/") != nil || find(es, "etc/f") == nil {
		t.Errorf("plain COPY dir /etc must not rewrite etc/: %v", names(es))
	}
	img, _ = appendT(t, base, []FileSpec{{Src: src, Dest: "/etc", UID: 5, GID: 6}}, AppendOptions{})
	if e := find(lastLayer(t, img), "etc/"); e == nil || e.hdr.Uid != 5 || e.hdr.Gid != 6 {
		t.Errorf("explicit --chown must emit the dest dir: %+v", e)
	}
	// an empty source dir over a non-empty base with nothing explicit has nothing to add: loud
	empty1 := t.TempDir()
	if _, err := appendT(t, base, []FileSpec{{Src: empty1, Dest: "/etc"}}, AppendOptions{}); err == nil {
		t.Error("nothing to add must fail loudly")
	}
}

func TestInspectBase(t *testing.T) {
	f := oneFile(t)
	base := baseOf(t, false,
		[]bf{
			{name: "./", typ: tar.TypeDir, mode: 0o755},
			{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
			{name: "usr/", typ: tar.TypeDir, mode: 0o755},
			{name: "usr/lib/", typ: tar.TypeDir, mode: 0o755},
			{name: "lib", typ: tar.TypeSymlink, link: "usr/lib", mode: 0o777},
			{name: "gone/", typ: tar.TypeDir, mode: 0o755},
			{name: "gone/old", mode: 0o644},
			{name: "opq/", typ: tar.TypeDir, mode: 0o755},
			{name: "opq/old/", typ: tar.TypeDir, mode: 0o755},
			{name: "afile", mode: 0o644},
		},
		[]bf{ // upper layer: whiteout of gone/, opaque opq/
			{name: ".wh.gone", mode: 0},
			{name: "opq/.wh..wh..opq", mode: 0},
		})
	in := AppendOptions{InspectBase: true}
	es := func(specs ...FileSpec) []tarEntry {
		t.Helper()
		img, err := appendT(t, base, specs, in)
		if err != nil {
			t.Fatal(err)
		}
		return lastLayer(t, img)
	}
	got := es(FileSpec{Src: f, Dest: "/tmp/new/f"})
	if find(got, "tmp/") != nil || find(got, "tmp/new/") == nil || find(got, "tmp/new/f") == nil {
		t.Errorf("tmp exists, tmp/new does not: %v", names(got))
	}
	got = es(FileSpec{Src: f, Dest: "/gone/x/f"}) // whiteout: gone/ is absent
	if find(got, "gone/") == nil || find(got, "gone/x/") == nil {
		t.Errorf("whiteout must make gone/ absent: %v", names(got))
	}
	got = es(FileSpec{Src: f, Dest: "/opq/old/f"}) // opaque dir hides lower opq/old
	if find(got, "opq/") != nil || find(got, "opq/old/") == nil {
		t.Errorf("opaque dir hides lower opq/old but opq/ itself exists: %v", names(got))
	}
	for _, bad := range []FileSpec{
		{Src: f, Dest: "/lib/x"},   // below a base symlink
		{Src: f, Dest: "/afile/x"}, // below a base file
		{Src: f, Dest: "/usr/lib"}, // file over a base directory (Docker would copy into it)
		{Src: f, Dest: "/lib"},     // file over a base symlink is fine, handled below
	} {
		_, err := appendT(t, base, []FileSpec{bad}, in)
		if bad.Dest == "/lib" {
			if err != nil {
				t.Errorf("replacing a symlink by a file is allowed: %v", err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s must fail loudly with InspectBase", bad.Dest)
		}
	}
	// dir source whose dest root exists in base: dest dir entry dropped
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a"), "a", 0o644)
	got = es(FileSpec{Src: src, Dest: "/usr", UID: 3, GID: 3})
	if find(got, "usr/") != nil || find(got, "usr/a") == nil {
		t.Errorf("existing dest dir must be left alone: %v", names(got))
	}
	// dir source over a base file: loud
	if _, err := appendT(t, base, []FileSpec{{Src: src, Dest: "/afile"}}, in); err == nil {
		t.Error("directory over a base file must fail")
	}
}

func TestMkdir(t *testing.T) {
	spec := []FileSpec{{Dest: "/app/work", Mkdir: true}}
	img, err := appendT(t, empty.Image, spec, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es := lastLayer(t, img)
	if len(es) != 2 || es[1].hdr.Name != "app/work/" || es[1].hdr.Mode != 0o755 || es[1].hdr.Uid != 0 {
		t.Errorf("scratch mkdir: %v", names(es))
	}
	base := baseOf(t, false, []bf{{name: "app/", typ: tar.TypeDir, mode: 0o750}})
	if _, err := appendT(t, base, spec, AppendOptions{}); err == nil || !strings.Contains(err.Error(), "InspectBase") {
		t.Errorf("mkdir over a non-empty base without inspection must fail loudly: %v", err)
	}
	img, err = appendT(t, base, spec, AppendOptions{InspectBase: true})
	if err != nil {
		t.Fatal(err)
	}
	es = lastLayer(t, img)
	if len(es) != 1 || es[0].hdr.Name != "app/work/" { // app/ exists: untouched
		t.Errorf("inspect mkdir: %v", names(es))
	}
	// exists already: no new layer, base returned unchanged
	base2 := baseOf(t, false, []bf{{name: "app/", typ: tar.TypeDir, mode: 0o750}, {name: "app/work/", typ: tar.TypeDir, mode: 0o700}})
	img, err = AppendFiles(base2, spec, AppendOptions{InspectBase: true})
	if err != nil || img != base2 {
		t.Errorf("existing dir must return base unchanged: %v", err)
	}
	// owner and mode
	img, _ = appendT(t, empty.Image, []FileSpec{{Dest: "/w", Mkdir: true, UID: 7, GID: 8, DirMode: 0o700, DirModeSet: true}}, AppendOptions{})
	if e := find(lastLayer(t, img), "w/"); e == nil || e.hdr.Uid != 7 || e.hdr.Gid != 8 || e.hdr.Mode != 0o700 {
		t.Errorf("mkdir owner/mode: %+v", e)
	}
}

func TestMediaTypesConsistent(t *testing.T) {
	f := oneFile(t)
	mts := func(img v1.Image) (types.MediaType, types.MediaType, []types.MediaType) {
		t.Helper()
		mt, _ := img.MediaType()
		m, err := img.Manifest()
		if err != nil {
			t.Fatal(err)
		}
		var ls []types.MediaType
		for _, l := range m.Layers {
			ls = append(ls, l.MediaType)
		}
		return mt, m.Config.MediaType, ls
	}
	// OCI base -> OCI layer
	ociBase := baseOf(t, true, []bf{{name: "a", mode: 0o644}})
	img, err := appendT(t, ociBase, []FileSpec{{Src: f, Dest: "/f"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mt, cmt, ls := mts(img)
	if mt != types.OCIManifestSchema1 || cmt != types.OCIConfigJSON || ls[1] != types.OCILayer || ls[0] != types.OCILayer {
		t.Errorf("OCI base: %v %v %v", mt, cmt, ls)
	}
	// Docker base -> Docker layer
	dockerBase := baseOf(t, false, []bf{{name: "a", mode: 0o644}})
	img, _ = appendT(t, dockerBase, []FileSpec{{Src: f, Dest: "/f"}}, AppendOptions{})
	mt, cmt, ls = mts(img)
	if mt != types.DockerManifestSchema2 || cmt != types.DockerConfigJSON || ls[1] != types.DockerLayer {
		t.Errorf("Docker base: %v %v %v", mt, cmt, ls)
	}
	// layout output is OCI whatever the base was, and its digest is stable
	var digests []string
	for i := 0; i < 2; i++ {
		img, err := appendT(t, dockerBase, []FileSpec{{Src: f, Dest: "/f"}}, AppendOptions{Epoch: 9})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "l")
		if err := WriteLayout(img, dir); err != nil {
			t.Fatal(err)
		}
		back, err := Open(dir, RemoteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		mt, cmt, ls = mts(back)
		if mt != types.OCIManifestSchema1 || cmt != types.OCIConfigJSON {
			t.Errorf("layout manifest/config: %v %v", mt, cmt)
		}
		for _, l := range ls {
			if !strings.HasPrefix(string(l), "application/vnd.oci.image.layer.") {
				t.Errorf("layout layer type %v", l)
			}
		}
		d, _ := back.Digest()
		digests = append(digests, d.String())
		// blobs are untouched: config digest equals the Docker image's
		a, _ := img.ConfigName()
		b, _ := back.ConfigName()
		if a != b {
			t.Errorf("config digest changed %s -> %s", a, b)
		}
		if _, err := ToOCI(back); err != nil {
			t.Fatal(err)
		}
	}
	if digests[0] != digests[1] {
		t.Errorf("layout digest not stable: %v", digests)
	}
	// ToOCI of an OCI image is the identity
	if o, _ := ToOCI(ociBase); o != ociBase {
		t.Error("ToOCI must not wrap an OCI image")
	}
	// scratch + layout
	img, _ = appendT(t, empty.Image, []FileSpec{{Src: f, Dest: "/f"}}, AppendOptions{})
	dir := filepath.Join(t.TempDir(), "l")
	if err := WriteLayout(img, dir); err != nil {
		t.Fatal(err)
	}
	back, _ := Open(dir, RemoteOptions{})
	if mt, _, ls := mts(back); mt != types.OCIManifestSchema1 || ls[0] != types.OCILayer {
		t.Errorf("scratch layout: %v %v", mt, ls)
	}
}

type fakeInfo struct {
	mode fs.FileMode
	size int64
}

func (f fakeInfo) Name() string       { return "x" }
func (f fakeInfo) Size() int64        { return f.size }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return nil }

// D-023 / KD-007: special bits of context files and directories are cleared
// unless set explicitly. Synthetic modes, so it runs on every OS.
func TestContextSpecialBitsCleared(t *testing.T) {
	cases := []struct {
		name string
		mode fs.FileMode
		want int64
	}{
		{"setuid file", 0o755 | fs.ModeSetuid, 0o755},
		{"setgid file", 0o755 | fs.ModeSetgid, 0o755},
		{"sticky file", 0o777 | fs.ModeSticky, 0o777},
		{"plain 0600", 0o600, 0o600},
		{"setuid dir", fs.ModeDir | 0o755 | fs.ModeSetuid, 0o755},
		{"sticky dir", fs.ModeDir | 0o777 | fs.ModeSticky, 0o777},
	}
	for _, c := range cases {
		es := map[string]*entry{}
		if err := add(es, FileSpec{}, false, "f", "unused", fakeInfo{mode: c.mode}); err != nil {
			t.Fatal(err)
		}
		if got := es["f"].mode; got != c.want {
			t.Errorf("%s: mode %o, want %o", c.name, got, c.want)
		}
	}
	// explicit Mode / DirMode still sets the special bits
	es := map[string]*entry{}
	if err := add(es, FileSpec{Mode: 0o755 | fs.ModeSetuid}, false, "f", "unused", fakeInfo{mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if got := es["f"].mode; got != 0o4755 {
		t.Errorf("explicit setuid: %o", got)
	}
	if err := add(es, FileSpec{DirMode: 0o777 | fs.ModeSticky}, false, "d", "unused", fakeInfo{mode: fs.ModeDir | 0o700}); err != nil {
		t.Fatal(err)
	}
	if got := es["d"].mode; got != 0o1777 {
		t.Errorf("explicit sticky dir: %o", got)
	}
}
