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

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

type exEnt struct {
	name     string
	typ      byte
	mode     int64
	body     string // content, or link target
	devMajor int64
}

func exLayer(t *testing.T, ents []exEnt) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode}
		switch e.typ {
		case tar.TypeReg:
			h.Size = int64(len(e.body))
		case tar.TypeSymlink, tar.TypeLink:
			h.Linkname = e.body
		case tar.TypeChar:
			h.Devmajor = e.devMajor
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func exImage(t *testing.T, layers ...[]exEnt) v1.Image {
	t.Helper()
	img := empty.Image
	for _, ents := range layers {
		var err error
		if img, err = mutate.AppendLayers(img, exLayer(t, ents)); err != nil {
			t.Fatal(err)
		}
	}
	return img
}

// skipOnWindows: a type=local export writes a Linux filesystem, with Unix mode bits and symlinks. Windows has no
// Unix mode bits, and creating symlinks needs a privilege that CI does not have, so these checks only run elsewhere.
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes and symlinks: not checked on Windows")
	}
}

func TestWriteFilesystemDir(t *testing.T) {
	// On Windows the symlink entry and the Unix mode checks are left out (see skipOnWindows); whiteouts, the upper
	// layer, contents, the hard link, mtime and the second export into the same directory run everywhere.
	win := runtime.GOOS == "windows"
	lower := []exEnt{
		{"etc/", tar.TypeDir, 0o755, "", 0},
		{"etc/conf", tar.TypeReg, 0o640, "conf", 0},
		{"etc/gone", tar.TypeReg, 0o644, "old", 0},
		{"bin/", tar.TypeDir, 0o755, "", 0},
		{"bin/su", tar.TypeReg, 0o4755, "su", 0},
		{"bin/hard", tar.TypeLink, 0, "bin/su", 0},
		{"ro/", tar.TypeDir, 0o555, "", 0},
		{"ro/f", tar.TypeReg, 0o444, "ro", 0},
		{"dev/", tar.TypeDir, 0o755, "", 0},
		{"dev/null", tar.TypeChar, 0o666, "", 1},
	}
	if !win {
		lower = append(lower, exEnt{"bin/sh", tar.TypeSymlink, 0o777, "/bin/busybox", 0})
	}
	img := exImage(t, lower, []exEnt{
		{"etc/.wh.gone", tar.TypeReg, 0, "", 0},    // whiteout: gone
		{"etc/conf", tar.TypeReg, 0o600, "new", 0}, // upper layer wins
	})
	dir := filepath.Join(t.TempDir(), "out")
	st, err := WriteFilesystemDir(img, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "ro"), 0o755) })
	if st.Skipped != 1 {
		t.Errorf("skipped %d, want 1 (dev/null)", st.Skipped)
	}
	check := func(name string, mode fs.FileMode, body string) {
		t.Helper()
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		if !win && fi.Mode() != mode {
			t.Errorf("%s: mode %v want %v", name, fi.Mode(), mode)
		}
		if body != "" {
			if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != body {
				t.Errorf("%s: %q want %q", name, b, body)
			}
		}
	}
	check("etc/conf", 0o600, "new")
	check("bin/su", 0o755|fs.ModeSetuid, "su")
	check("ro", 0o555|fs.ModeDir, "")
	check("ro/f", 0o444, "ro")
	if _, err := os.Lstat(filepath.Join(dir, "etc/gone")); !os.IsNotExist(err) {
		t.Errorf("whiteout not applied: %v", err)
	}
	if l, err := os.Readlink(filepath.Join(dir, "bin/sh")); !win && (err != nil || l != "/bin/busybox") {
		t.Errorf("symlink %q %v", l, err)
	}
	a, _ := os.Stat(filepath.Join(dir, "bin/su"))
	b, _ := os.Stat(filepath.Join(dir, "bin/hard"))
	if a == nil || b == nil || !os.SameFile(a, b) { // os.SameFile: inode on Unix, file ID on Windows
		t.Errorf("hard link not linked")
	}
	if fi, err := os.Stat(filepath.Join(dir, "etc/conf")); err != nil || fi.ModTime().Unix() != 0 {
		t.Errorf("mtime from the image (0 here): %v %v", fi, err)
	}
	// a second export into the same directory replaces files (buildx does too)
	if _, err := WriteFilesystemDir(img, dir, ""); err != nil {
		t.Errorf("second export: %v", err)
	}
}

// Nothing in the image or in an existing destination may make the export
// write outside the destination.
func TestWriteFilesystemDirStaysInside(t *testing.T) {
	outside := t.TempDir()
	raw := func(ents []exEnt) io.Reader { // a crafted tar stream, not flattened by go-containerregistry
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range ents {
			h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.body}
			if e.typ == tar.TypeReg {
				h.Size, h.Linkname = int64(len(e.body)), ""
			}
			tw.WriteHeader(h)
			if e.typ == tar.TypeReg {
				tw.Write([]byte(e.body))
			}
		}
		tw.Close()
		return &buf
	}
	for name, ents := range map[string][]exEnt{
		"relative symlink": {{"esc", tar.TypeSymlink, 0o777, "../../../../../../" + outside, 0}, {"esc/pwned", tar.TypeReg, 0o644, "x", 0}},
		"absolute symlink": {{"esc", tar.TypeSymlink, 0o777, outside, 0}, {"esc/pwned", tar.TypeReg, 0o644, "x", 0}},
		"dir via symlink":  {{"esc", tar.TypeSymlink, 0o777, outside, 0}, {"esc/sub/pwned", tar.TypeReg, 0o644, "x", 0}},
		"dotdot name":      {{"../pwned", tar.TypeReg, 0o644, "x", 0}},
		"hard link out":    {{"h", tar.TypeLink, 0, "../../../../" + outside + "/victim", 0}},
	} {
		os.WriteFile(filepath.Join(outside, "victim"), []byte("v"), 0o644)
		dir := filepath.Join(t.TempDir(), "out")
		_, err := writeDir(raw(ents), dir, "")
		if _, serr := os.Lstat(filepath.Join(outside, "pwned")); serr == nil {
			t.Fatalf("%s: wrote outside the destination", name)
		}
		if _, serr := os.Lstat(filepath.Join(outside, "sub")); serr == nil {
			t.Fatalf("%s: created a directory outside the destination", name)
		}
		if name != "dotdot name" && err == nil {
			t.Errorf("%s: no error", name)
		}
		if name == "dotdot name" && err == nil {
			t.Errorf("%s: a name leaving the root must be an error", name)
		}
	}
	// the flattened path drops such entries (go-containerregistry), also without error
	img := exImage(t, []exEnt{{"esc", tar.TypeSymlink, 0o777, outside, 0}, {"esc/pwned", tar.TypeReg, 0o644, "x", 0}})
	WriteFilesystemDir(img, filepath.Join(t.TempDir(), "out"), "")
	if _, serr := os.Lstat(filepath.Join(outside, "pwned")); serr == nil {
		t.Fatal("flattened image wrote outside the destination")
	}
	// an existing symlink in the destination is replaced, not followed
	dir := t.TempDir()
	target := filepath.Join(outside, "victim")
	os.WriteFile(target, []byte("keep"), 0o644)
	os.Symlink(target, filepath.Join(dir, "f"))
	if _, err := WriteFilesystemDir(exImage(t, []exEnt{{"f", tar.TypeReg, 0o644, "new", 0}}), dir, ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("followed an existing symlink: victim is %q", b)
	}
	if fi, _ := os.Lstat(filepath.Join(dir, "f")); fi == nil || !fi.Mode().IsRegular() {
		t.Errorf("f not replaced by a file")
	}
	// a directory where the image has a file is an error, not a silent RemoveAll
	dir = t.TempDir()
	os.MkdirAll(filepath.Join(dir, "f", "keep"), 0o755)
	if _, err := WriteFilesystemDir(exImage(t, []exEnt{{"f", tar.TypeReg, 0o644, "new", 0}}), dir, ""); err == nil || !strings.Contains(err.Error(), "exists as a directory") {
		t.Errorf("file over a directory: %v", err)
	}
}

func TestWriteFilesystemTar(t *testing.T) {
	a := exImage(t, []exEnt{{"d/", tar.TypeDir, 0o755, "", 0}, {"d/f", tar.TypeReg, 0o644, "a", 0}, {"d/l", tar.TypeLink, 0, "d/f", 0},
		{"d/abs", tar.TypeSymlink, 0o777, "/d/f", 0}, {"d/rel", tar.TypeSymlink, 0o777, "f", 0}})
	b := exImage(t, []exEnt{{"g", tar.TypeReg, 0o600, "b", 0}})
	list := func(imgs []v1.Image, pre []string) string {
		var buf bytes.Buffer
		if err := WriteFilesystemTar(imgs, pre, &buf); err != nil {
			t.Fatal(err)
		}
		var out []string
		tr := tar.NewReader(&buf)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			out = append(out, h.Name+">"+h.Linkname)
		}
		return strings.Join(out, " ")
	}
	if got := list([]v1.Image{a}, nil); got != "d/> d/f> d/l>d/f d/abs>/d/f d/rel>f" {
		t.Errorf("one image: %s", got)
	}
	if got := list([]v1.Image{a, b}, []string{"linux_amd64", "linux_arm64"}); got != "linux_amd64/> linux_amd64/d/> linux_amd64/d/f> linux_amd64/d/l>linux_amd64/d/f linux_amd64/d/abs>/linux_amd64/d/f linux_amd64/d/rel>f linux_arm64/> linux_arm64/g>" {
		t.Errorf("two platforms: %s", got)
	}
}

// buildx prefixes absolute symlink targets with the platform directory in a
// multi-platform local export; relative targets are kept (probe T27, D-082).
func TestWriteFilesystemDirLinkPrefix(t *testing.T) {
	skipOnWindows(t)
	img := exImage(t, []exEnt{{"abs", tar.TypeSymlink, 0o777, "/bin/busybox", 0}, {"rel", tar.TypeSymlink, 0o777, "busybox", 0}})
	dir := t.TempDir()
	if _, err := WriteFilesystemDir(img, dir, "linux_amd64"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"abs": "/linux_amd64/bin/busybox", "rel": "busybox"} {
		if l, _ := os.Readlink(filepath.Join(dir, name)); l != want {
			t.Errorf("%s -> %q, want %q", name, l, want)
		}
	}
}

// Reviewer finding on PR #140: a read-only directory from a lower layer with a
// file added by an upper layer. The flattener lists the upper layer first, so
// the file comes before its directory's entry; a second export into the same
// destination must still work (also as non-root). Also a parent without the
// owner x bit, whose child mode must be set first.
func TestWriteFilesystemDirReexportReadOnly(t *testing.T) {
	skipOnWindows(t)
	img := exImage(t, []exEnt{
		{"ro/", tar.TypeDir, 0o555, "", 0},
		{"ro/lower", tar.TypeReg, 0o444, "l", 0},
		{"nox/", tar.TypeDir, 0o644, "", 0},
		{"nox/sub/", tar.TypeDir, 0o700, "", 0},
	}, []exEnt{
		{"ro/upper", tar.TypeReg, 0o444, "u", 0},
	})
	dir := t.TempDir()
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "ro"), 0o755); os.Chmod(filepath.Join(dir, "nox"), 0o755) })
	for i := 0; i < 2; i++ {
		if _, err := WriteFilesystemDir(img, dir, ""); err != nil {
			t.Fatalf("export %d: %v", i+1, err)
		}
	}
	for name, want := range map[string]fs.FileMode{"ro": fs.ModeDir | 0o555, "nox": fs.ModeDir | 0o644} {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || fi.Mode() != want {
			t.Errorf("%s: %v %v want %v", name, fi, err, want)
		}
	}
	os.Chmod(filepath.Join(dir, "nox"), 0o755)
	if fi, err := os.Lstat(filepath.Join(dir, "nox", "sub")); err != nil || fi.Mode() != fs.ModeDir|0o700 {
		t.Errorf("nox/sub: %v %v", fi, err)
	}
	// a read-only directory that is only in the destination keeps its mode
	keep := filepath.Join(dir, "mine")
	os.MkdirAll(keep, 0o755)
	os.WriteFile(filepath.Join(keep, "x"), nil, 0o644)
	os.Chmod(keep, 0o500)
	t.Cleanup(func() { os.Chmod(keep, 0o755) })
	img2 := exImage(t, []exEnt{{"mine/new", tar.TypeReg, 0o644, "n", 0}})
	if _, err := WriteFilesystemDir(img2, dir, ""); err != nil {
		t.Fatalf("into a read-only destination directory: %v", err)
	}
	if fi, _ := os.Lstat(keep); fi == nil || fi.Mode() != fs.ModeDir|0o500 {
		t.Errorf("destination directory mode not restored: %v", fi)
	}
}
