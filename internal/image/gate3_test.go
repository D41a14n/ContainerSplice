package image

import (
	"archive/tar"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Every layer builder (context COPY, COPY --from, WORKDIR/Mkdir) gives its new
// layer the media type of the base manifest, and the OCI form of every output
// kind has OCI types in manifest, config and all layers (gate run 3, D-026).
func TestAllLayerBuildersFollowBaseMediaType(t *testing.T) {
	f := oneFile(t)
	src := cfImage(t, []cfEnt{{name: "app/", typ: tar.TypeDir}, {name: "app/x", body: "x"}})
	baseDocker := baseOf(t, false, []bf{{name: "etc/", typ: tar.TypeDir, mode: 0o755}})
	baseOCI := baseOf(t, true, []bf{{name: "etc/", typ: tar.TypeDir, mode: 0o755}})
	scratch, err := Open("scratch", RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		base v1.Image
		want types.MediaType
	}{{"scratch", scratch, types.DockerLayer}, {"docker base", baseDocker, types.DockerLayer}, {"oci base", baseOCI, types.OCILayer}} {
		img, err := appendT(t, c.base, []FileSpec{{Src: f, Dest: "/opt/f"}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v, err := NewView(src)
		if err != nil {
			t.Fatal(err)
		}
		img, err = AppendFrom(img, v, []FromSpec{{Src: "/app", Dest: "/from"}}, FromOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Release(img) })
		img, err = appendT(t, img, []FileSpec{{Mkdir: true, Dest: "/work/dir"}}, AppendOptions{InspectBase: true})
		if err != nil {
			t.Fatal(err)
		}
		ls, _ := img.Layers()
		nbase, _ := c.base.Layers()
		if len(ls) != len(nbase)+3 {
			t.Fatalf("%s: want 3 new layers, got %d", c.name, len(ls)-len(nbase))
		}
		for i := len(nbase); i < len(ls); i++ {
			if mt, _ := ls[i].MediaType(); mt != c.want {
				t.Errorf("%s: new layer %d has media type %s, want %s", c.name, i, mt, c.want)
			}
		}
		// the OCI form (what push and layout store) is consistent everywhere
		oci, err := ToOCI(img)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := oci.Manifest()
		if mt, _ := oci.MediaType(); mt != types.OCIManifestSchema1 || m.Config.MediaType != types.OCIConfigJSON {
			t.Errorf("%s: manifest %s config %s", c.name, mt, m.Config.MediaType)
		}
		for i, l := range m.Layers {
			if l.MediaType != types.OCILayer {
				t.Errorf("%s: OCI layer %d has media type %s", c.name, i, l.MediaType)
			}
		}
		// push and layout use the same image, so the same digest
		dir := filepath.Join(t.TempDir(), "l")
		if err := WriteLayout(oci, dir); err != nil {
			t.Fatal(err)
		}
		back, err := Open(dir, RemoteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		a, _ := oci.Digest()
		b, _ := back.Digest()
		if a != b {
			t.Errorf("%s: layout digest %s != image digest %s", c.name, b, a)
		}
	}
}

// D-027: the Docker --chmod rule for directories, measured in
// bench/probes/chmod-dir (Docker 29.1.3). M is the --chmod value.
//  1. directories created ABOVE the copied content (implicit parents, created
//     destination directory): M & 0777 & ^022, special bits dropped; without
//     --chmod 0755 (the destination directory never takes the source mode);
//  2. everything INSIDE the copied tree: exactly M, special bits kept;
//  3. a single file gets exactly M, created parents follow rule 1;
//     KD-011 (intentional): a created directory without any owner bit after
//     rule 1 stays 0755.
func TestChmodRuleForDirectories(t *testing.T) {
	src := t.TempDir()
	os.Chmod(src, 0o700) // source directory mode must not leak into the destination
	writeFile(t, filepath.Join(src, "f"), "f", 0o644)
	if err := os.MkdirAll(filepath.Join(src, "s"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, "s", "g"), "g", 0o644)
	one := oneFile(t)
	// created directories, exactly as measured (bench/probes/chmod-dir and chmod-dir-2): the mask clears only
	// group/other write and the special bits
	// (values with no owner bit left, 0000/0020/0002/0070/0007, are floored to 0755: KD-011, Docker gives 0000/0050/0005)
	probe := map[string]int64{"0644": 0o644, "0755": 0o755, "0700": 0o700, "0000": 0o755, "0777": 0o755, "1777": 0o755, "4755": 0o755, "2755": 0o755,
		"0640": 0o640, "0222": 0o200, "0707": 0o705, "0020": 0o755, "0002": 0o755, "0660": 0o640, "0770": 0o750, "0664": 0o644, "0070": 0o755, "0007": 0o755}
	for chmod, want := range probe {
		m, _ := ParseChmod(chmod)
		img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/a/b/d", Mode: m, ModeSet: true, DirMode: m, DirModeSet: true}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if e := find(lastLayer(t, img), "a/b/d/"); e == nil || e.hdr.Mode != want {
			t.Errorf("--chmod=%s: created destination = %+v, probe says %04o", chmod, e, want)
		}
	}
	for _, chmod := range []string{"0644", "0755", "0700", "0000", "0777", "1777", "4755", "2755", "0640", "0222", "0707", "0020", "0002", "0660", "0770"} {
		m, err := ParseChmod(chmod)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.ParseUint(chmod, 8, 32)
		perm := int64(n) & 0o777
		created := perm &^ 0o022 // rule 1
		if created&0o700 == 0 {
			created = 0o755 // KD-011
		}
		parent := created
		exact := int64(n) // rule 2/3: special bits kept
		spec := FileSpec{Src: src, Dest: "/a/b/d", Mode: m, ModeSet: true, DirMode: m, DirModeSet: true}
		img, err := appendT(t, empty.Image, []FileSpec{spec}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		es := lastLayer(t, img)
		want := map[string]int64{"a/": parent, "a/b/": parent, "a/b/d/": created, "a/b/d/s/": exact, "a/b/d/s/g": exact, "a/b/d/f": exact}
		for name, w := range want {
			if e := find(es, name); e == nil || e.hdr.Mode != w {
				t.Errorf("--chmod=%s dir source: %s = %+v, want %04o", chmod, name, e, w)
			}
		}
		// single file: exactly M, parents by rule 1
		img, err = appendT(t, empty.Image, []FileSpec{{Src: one, Dest: "/x/y/file", Mode: m, ModeSet: true, DirMode: m, DirModeSet: true}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		es = lastLayer(t, img)
		for name, w := range map[string]int64{"x/": parent, "x/y/": parent, "x/y/file": exact} {
			if e := find(es, name); e == nil || e.hdr.Mode != w {
				t.Errorf("--chmod=%s single file: %s = %+v, want %04o", chmod, name, e, w)
			}
		}
	}
}

// Without --chmod: created parents and the destination directory are 0755
// root:root (or the --chown owner), whatever the source directory's mode;
// inside the tree the source modes are kept.
func TestCreatedDirsWithoutChmod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source directory modes are synthetic on Windows")
	}
	src := t.TempDir()
	os.Chmod(src, 0o700)
	if err := os.MkdirAll(filepath.Join(src, "s"), 0o750); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(src, "s"), 0o750)
	writeFile(t, filepath.Join(src, "s", "g"), "g", 0o600)
	for _, c := range []struct{ uid, gid int }{{0, 0}, {1000, 1000}} {
		img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/data/d", UID: c.uid, GID: c.gid}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		es := lastLayer(t, img)
		for name, w := range map[string]int64{"data/": 0o755, "data/d/": 0o755, "data/d/s/": 0o750, "data/d/s/g": 0o600} {
			e := find(es, name)
			if e == nil || e.hdr.Mode != w || e.hdr.Uid != c.uid || e.hdr.Gid != c.gid {
				t.Errorf("chown %d: %s = %+v, want %04o owner %d:%d", c.uid, name, e, w, c.uid, c.gid)
			}
		}
	}
}

// Probe 2 (b): without --chmod the created destination is 0755 for ANY source
// directory mode; the content keeps its modes.
func TestDestinationDirIs0755ForAnySourceMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source directory modes are synthetic on Windows")
	}
	for _, mode := range []os.FileMode{0o700, 0o711, 0o750, 0o777, 0o555} {
		src := t.TempDir()
		writeFile(t, filepath.Join(src, "f"), "f", 0o644)
		if err := os.Chmod(src, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(src, 0o755) })
		img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/x/d"}}, AppendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		es := lastLayer(t, img)
		if e := find(es, "x/d/"); e == nil || e.hdr.Mode != 0o755 {
			t.Errorf("source dir %04o: destination %+v, want 0755", mode, e)
		}
	}
}

// Probe 2 (e): symlinks keep mode 0777 and --chmod is not applied to them; a
// hard link in the context is copied as a regular file carrying M (equivalent
// in the merged view to Docker's hardlink entry whose header carries M).
func TestChmodWithSymlinkAndHardlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks/hard links are not available here")
	}
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "f", 0o644)
	if err := os.Symlink("f", filepath.Join(src, "sl")); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := os.Link(filepath.Join(src, "f"), filepath.Join(src, "hl")); err != nil {
		t.Skip("hard links unavailable")
	}
	m, _ := ParseChmod("0640")
	img, err := appendT(t, empty.Image, []FileSpec{{Src: src, Dest: "/d", Mode: m, ModeSet: true, DirMode: m, DirModeSet: true, UID: 7, GID: 8}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	es := lastLayer(t, img)
	if e := find(es, "d/sl"); e == nil || e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Mode != 0o777 || e.hdr.Uid != 7 {
		t.Errorf("symlink: %+v", e)
	}
	for _, n := range []string{"d/f", "d/hl"} {
		if e := find(es, n); e == nil || e.hdr.Mode != 0o640 || e.hdr.Uid != 7 || e.body != "f" {
			t.Errorf("%s: %+v", n, e)
		}
	}
}
