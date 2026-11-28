package image

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// Filesystem export: the merged root filesystem of an image, as docker buildx
// writes it for -o type=local,dest=DIR and -o type=tar,dest=FILE (D-082).
// mutate.Extract flattens the layers (whiteouts and opaque directories
// applied, every path once). Owners and modification times come from the
// image; files written to a directory belong to the user running ctrsp, as
// with the docker CLI.

// cleanExportName returns the slash path of a tar entry relative to the root,
// "" for the root itself, or an error for a path that leaves the root.
func cleanExportName(name string) (string, error) {
	n := path.Clean(strings.TrimLeft(name, "/")) // an absolute name is relative to the root, as in layers
	if n == "." {
		return "", nil
	}
	if n == ".." || strings.HasPrefix(n, "../") {
		return "", fmt.Errorf("entry %q leaves the root", name)
	}
	return n, nil
}

// WriteFilesystemTar writes the merged filesystem of each image to w as one tar
// stream. With prefixes (one per image) every name and hard-link target is put
// under its prefix directory, as buildx does for several platforms
// ("linux_amd64/..."), and so is every ABSOLUTE symlink target ("/bin/busybox"
// becomes "/linux_amd64/bin/busybox", as buildx 0.30.1 writes it; relative
// targets are kept); a nil prefixes means one image at the root.
func WriteFilesystemTar(imgs []v1.Image, prefixes []string, w io.Writer) error {
	tw := tar.NewWriter(w)
	for i, img := range imgs {
		pre := ""
		if prefixes != nil {
			pre = prefixes[i]
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: pre + "/", Mode: 0o755, ModTime: time.Unix(DefaultEpoch(), 0).UTC(), Format: tar.FormatPAX}); err != nil {
				return err
			}
		}
		if err := eachExportEntry(img, func(h *tar.Header, name string, r io.Reader) error {
			h.Name = name
			if pre != "" {
				h.Name = pre + "/" + name
				if h.Typeflag == tar.TypeLink {
					ln, err := cleanExportName(h.Linkname)
					if err != nil {
						return err
					}
					h.Linkname = pre + "/" + ln
				}
				if h.Typeflag == tar.TypeSymlink && strings.HasPrefix(h.Linkname, "/") {
					h.Linkname = "/" + pre + h.Linkname
				}
			}
			if h.Typeflag == tar.TypeDir {
				h.Name += "/"
			}
			h.Format = tar.FormatPAX
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg {
				_, err := io.Copy(tw, r)
				return err
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return tw.Close()
}

// eachExportEntry calls fn for every entry of the merged filesystem of img,
// with its cleaned name (the root entry is skipped).
func eachExportEntry(img v1.Image, fn func(h *tar.Header, name string, r io.Reader) error) error {
	rc := mutate.Extract(img)
	defer rc.Close()
	return eachTarEntry(rc, fn)
}

// eachTarEntry calls fn for every entry of the tar stream r, with its cleaned
// name (the root entry is skipped).
func eachTarEntry(r io.Reader, fn func(h *tar.Header, name string, r io.Reader) error) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the image filesystem: %w", err)
		}
		name, err := cleanExportName(h.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		if err := fn(h, name, tr); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
}

// ExportStats counts what WriteFilesystemDir could not write as such.
type ExportStats struct {
	Skipped int // device nodes and FIFOs (need privileges; buildx's local export skips them too)
}

// WriteFilesystemDir writes the merged filesystem of img into dir (created if
// missing). Existing files are replaced, as buildx's local export does; a
// directory in dir where the image has a non-directory is an error. All writes
// go through os.Root, so neither the image nor existing symlinks in dir can
// make it write outside dir. Directory modes and times are set last, so a
// read-only directory can still be filled. A non-empty linkPrefix (the
// platform directory of a multi-platform export, "linux_amd64") is put in
// front of every absolute symlink target, as buildx does.
func WriteFilesystemDir(img v1.Image, dir, linkPrefix string) (ExportStats, error) {
	rc := mutate.Extract(img)
	defer rc.Close()
	return writeDir(rc, dir, linkPrefix)
}

// writeDir writes the entries of the tar stream r into dir. The flattener of
// go-containerregistry already drops some hostile entries (a file below a
// symlink, a hard link to a missing path); os.Root is the defence that does
// not depend on it, and the tests feed writeDir crafted streams directly.
func writeDir(r io.Reader, dir, linkPrefix string) (ExportStats, error) {
	var st ExportStats
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return st, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return st, err
	}
	defer root.Close()
	type dirMeta struct {
		name  string
		mode  fs.FileMode
		mtime time.Time
	}
	var dirs []dirMeta
	// Directories already in dir that are not owner-writable (an earlier export
	// may have left them read-only) are made u+rwx before anything is written
	// into them, and get their mode back at the end unless the image sets one.
	// If the export fails partway, they stay writable and the image's directory
	// modes are not applied: the destination is then incomplete anyway. Every
	// ancestor is checked again for each entry; caching checked directories
	// would save Lstat calls on large images (review note on PR #140, not done).
	loosened := map[string]fs.FileMode{}
	writable := func(name string) error {
		fi, err := root.Lstat(name)
		if err != nil || !fi.IsDir() {
			return nil // missing (MkdirAll creates it 0755) or not a directory (handled by the caller)
		}
		if fi.Mode().Perm()&0o700 == 0o700 {
			return nil
		}
		if _, done := loosened[name]; !done {
			loosened[name] = fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		}
		return root.Chmod(name, fi.Mode().Perm()|0o700)
	}
	err = eachTarEntry(r, func(h *tar.Header, name string, r io.Reader) error {
		mode := fs.FileMode(h.Mode).Perm()
		if h.Mode&0o4000 != 0 {
			mode |= fs.ModeSetuid
		}
		if h.Mode&0o2000 != 0 {
			mode |= fs.ModeSetgid
		}
		if h.Mode&0o1000 != 0 {
			mode |= fs.ModeSticky
		}
		parts := strings.Split(name, "/")
		for i := 1; i <= len(parts); i++ { // every existing ancestor, and a directory entry itself
			if i == len(parts) && h.Typeflag != tar.TypeDir {
				break
			}
			if err := writable(strings.Join(parts[:i], "/")); err != nil {
				return err
			}
		}
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return err
			}
		}
		existing, lerr := root.Lstat(name)
		if lerr == nil && h.Typeflag != tar.TypeDir {
			if existing.IsDir() {
				return errors.New("exists as a directory in the destination")
			}
			if err := root.Remove(name); err != nil { // a file or symlink: replaced, never followed
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if lerr == nil && !existing.IsDir() {
				if err := root.Remove(name); err != nil {
					return err
				}
			}
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{name, mode, h.ModTime})
		case tar.TypeReg:
			f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, r); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if err := root.Chmod(name, mode); err != nil {
				return err
			}
			return root.Chtimes(name, h.ModTime, h.ModTime)
		case tar.TypeSymlink:
			target := h.Linkname
			if linkPrefix != "" && strings.HasPrefix(target, "/") {
				target = "/" + linkPrefix + target
			}
			return root.Symlink(target, name)
		case tar.TypeLink:
			target, err := cleanExportName(h.Linkname)
			if err != nil {
				return err
			}
			return root.Link(target, name)
		default: // character/block devices, FIFOs
			st.Skipped++
		}
		return nil
	})
	if err != nil {
		return st, err
	}
	// Final directory modes, deepest first: a parent's mode may remove the
	// permissions needed to change its children. The image's mode wins over a
	// restored one; only image directories get their time.
	final := map[string]dirMeta{}
	for name, mode := range loosened {
		final[name] = dirMeta{name: name, mode: mode}
	}
	for _, d := range dirs {
		final[d.name] = d
	}
	names := make([]string, 0, len(final))
	for n := range final {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		di, dj := strings.Count(names[i], "/"), strings.Count(names[j], "/")
		if di != dj {
			return di > dj
		}
		return names[i] < names[j]
	})
	for _, n := range names {
		d := final[n]
		if err := root.Chmod(n, d.mode); err != nil {
			return st, fmt.Errorf("%s: %w", n, err)
		}
		if !d.mtime.IsZero() {
			if err := root.Chtimes(n, d.mtime, d.mtime); err != nil {
				return st, fmt.Errorf("%s: %w", n, err)
			}
		}
	}
	return st, nil
}
