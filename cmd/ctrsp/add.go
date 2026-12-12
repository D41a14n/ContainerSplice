package main

import (
	"archive/tar"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// ADD for LOCAL sources (D-027 numbering is the lead's; see docs/language.md).
//
//   - Plain files, directories and wildcards behave exactly like COPY: the
//     sources go through copySpecs (destination rules, .dockerignore, symlink
//     escape check, --chown, --chmod) and AppendFiles, so there is one set of
//     mode rules.
//   - A source that is a tar archive (plain, gzip, bzip2, xz; recognised from
//     the CONTENT, never the name, like Docker) is extracted in-process into
//     the destination DIRECTORY. Nothing is written to the host filesystem
//     except one private temp file per archive holding the decompressed tar:
//     the archive is validated, turned into a read-only layer view and the
//     entries are streamed into the new layer by image.AppendFrom, which keeps
//     types, modes, owners, symlinks and hard links.
//   - URL, git, --checksum, --keep-git-dir and --unpack stay refused.

// Limits against archive bombs. Variables so tests can lower them.
var (
	maxArchiveEntries       = 500_000 // tar headers in one archive
	maxArchiveBytes   int64 = 2 << 30 // decompressed bytes of one archive (tar stream incl. padding); CTRSP_ADD_MAX_BYTES overrides
	maxArchiveName          = 4096    // bytes in one entry name
	maxArchiveDepth         = 128     // path components in one entry name
	xzDictCap               = 64 << 20
)

type compression int

const (
	compNone compression = iota
	compGzip
	compBzip2
	compXz
	compZstd
)

func (c compression) String() string {
	return [...]string{"tar", "gzip", "bzip2", "xz", "zstd"}[c]
}

func detectCompression(head []byte) compression {
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return compGzip
	case bytes.HasPrefix(head, []byte("BZh")):
		return compBzip2
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return compXz
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return compZstd
	}
	return compNone
}

// openPlain opens p and returns the DEcompressed stream and the detected
// compression. The caller closes the returned closer.
func openPlain(p string) (io.Reader, io.Closer, compression, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, 0, err
	}
	head := make([]byte, 6)
	n, _ := io.ReadFull(f, head)
	comp := detectCompression(head[:n])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, nil, 0, err
	}
	var r io.Reader = f
	switch comp {
	case compGzip:
		zr, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, comp, err
		}
		r = zr
	case compBzip2:
		r = bzip2.NewReader(f)
	case compXz:
		xr, err := xz.ReaderConfig{DictCap: xzDictCap}.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, comp, err
		}
		r = xr
	}
	return r, f, comp, nil
}

// isArchive follows Docker: the content is an archive if, after removing a
// recognised compression layer, it starts with a valid tar header.
func isArchive(p string) (bool, compression, error) {
	if f, err := os.Open(p); err == nil {
		head := make([]byte, 64)
		n, _ := io.ReadFull(f, head)
		f.Close()
		if d, ok := xzDictSize(head[:n]); ok && d > uint64(xzDictCap) {
			return false, compXz, fmt.Errorf("%s is an xz archive whose dictionary (%d bytes) is above the %d byte limit; refusing it instead of copying it as a plain file (not wired)", p, d, xzDictCap)
		}
	}
	// A later xz block can be over the limit too and be needed for the first tar
	// header: what the file is stays unknown, so it is refused, never copied.
	overLimit := func(err error) error {
		var big *lzma.ErrDictSize
		if errors.As(err, &big) {
			return fmt.Errorf("%s: %w; refusing it instead of copying it as a plain file (not wired)", p, err)
		}
		return nil
	}
	r, c, comp, err := openPlain(p)
	if err != nil {
		if e := overLimit(err); e != nil {
			return false, comp, e
		}
		if comp != compNone { // a damaged compressed stream is not an archive: copied as a plain file
			return false, comp, nil
		}
		return false, comp, err
	}
	defer c.Close()
	if comp == compZstd {
		return false, comp, fmt.Errorf("%s looks like a zstd file; extracting zstd archives is not wired into 'ctrsp build' yet (Docker may extract it, copying it as a file would differ)", p)
	}
	_, err = tar.NewReader(r).Next()
	if e := overLimit(err); e != nil {
		return false, comp, e
	}
	return err == nil, comp, nil
}

// addStep builds the layer of one ADD step on top of img.
func addStep(img v1.Image, s dockerfile.AddStep, ctxDir, workdir string, ig *dockerfile.Ignore, bo buildOpts, inspect bool) (v1.Image, error) {
	switch {
	case len(s.Remote) > 0:
		return nil, fmt.Errorf("ADD of a URL or git source (%s) is not wired into 'ctrsp build' (it needs network at build time): download and verify it yourself, then COPY it", s.Remote[0])
	case s.Checksum != "" || s.KeepGit != nil || s.Unpack != nil:
		return nil, fmt.Errorf("ADD --checksum/--keep-git-dir/--unpack apply to remote sources and are not wired into 'ctrsp build'")
	case len(s.Inline) > 0:
		// heredoc sources (ADD <<EOF /path): same engine path as COPY, never unpacked (D-030)
		return heredocAddStep(img, s, workdir, bo, inspect)
	}
	// ADD takes the same flags as COPY; --from does not exist for ADD.
	specs, err := copySpecs(dockerfile.CopyStep{FileOp: s.FileOp, FromStage: -1}, ctxDir, workdir, ig)
	if err != nil {
		return nil, fmt.Errorf("%s", strings.Replace(err.Error(), "COPY", "ADD", 1))
	}
	var archives []string
	plain := specs[:0:0]
	for _, sp := range specs {
		isArc := false
		if st, err := os.Stat(sp.Src); err == nil && st.Mode().IsRegular() {
			ok, _, err := isArchive(sp.Src)
			if err != nil {
				return nil, fmt.Errorf("ADD source %q: %w", sp.Src, err)
			}
			isArc = ok
		}
		if isArc {
			archives = append(archives, sp.Src)
		} else {
			plain = append(plain, sp)
		}
	}
	opts := bo.appendOpts(s.Text(), inspect)
	opts.Link = linkLayer(s.FileOp)
	switch {
	case len(archives) == 0:
		return image.AppendFiles(img, plain, opts)
	case len(plain) > 0:
		return nil, fmt.Errorf("ADD mixes archives (%d) and other sources (%d); use one ADD per kind (not wired: Docker puts both in one layer)", len(archives), len(plain))
	}
	return addArchives(img, s, archives, specs[0].UID, specs[0].GID, workdir, bo, inspect)
}

// addArchives extracts the archives, in order, into the destination directory
// of s (later archives overwrite earlier ones, like sequential extraction).
func addArchives(img v1.Image, s dockerfile.AddStep, archives []string, uid, gid int, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	if s.Chmod != "" {
		return nil, fmt.Errorf("ADD --chmod with an archive source is not wired into 'ctrsp build' yet (Docker's rule for extracted entries is unverified)")
	}
	dest := s.Dest
	if !path.IsAbs(dest) {
		dest = path.Join(workdir, dest)
	}
	dest = path.Clean(dest)
	var owner *[2]int
	if s.Chown != "" {
		owner = &[2]int{uid, gid}
	}
	var layers []v1.Layer
	for _, a := range archives {
		tmp, err := extractToTemp(a, owner)
		if err != nil {
			return nil, fmt.Errorf("ADD archive %q: %w", a, err)
		}
		defer os.Remove(tmp)
		layers = append(layers, plainTarLayer{tmp})
	}
	view, err := image.NewView(tarImage{Image: empty.Image, layers: layers})
	if err != nil {
		return nil, fmt.Errorf("ADD archive: %w", err)
	}
	// --chown was applied to the archive's own entries while it was copied to
	// the temp file (extractToTemp), not here: directories that exist only
	// implicitly (no tar entry) must stay root:root, as in Docker.
	fo := bo.fromOpts(s.Text(), inspect)
	fo.Link = linkLayer(s.FileOp)
	if fo.Link {
		// a --link layer holds the directories above the destination, owned by --chown (measured)
		fo.AboveDest, fo.AboveOwner = dest, owner
	}
	// --chown reaches the directories ADD creates above the extracted entries
	// (D-036): that makes the step inspect the base like any owned COPY
	fo.OwnedDirs = owner != nil && (owner[0] != 0 || owner[1] != 0)
	return image.AppendFrom(img, view, []image.FromSpec{{Src: "/", Dest: dest, IntoDir: true}}, fo)
}

// plainTarLayer is an uncompressed tar file seen as a layer. Only
// Uncompressed is meaningful; the view never asks for digests.
type plainTarLayer struct{ path string }

var errNoDigest = errors.New("not available for an ADD archive view")

func (l plainTarLayer) Uncompressed() (io.ReadCloser, error) { return os.Open(l.path) }
func (plainTarLayer) Digest() (v1.Hash, error)               { return v1.Hash{}, errNoDigest }
func (plainTarLayer) DiffID() (v1.Hash, error)               { return v1.Hash{}, errNoDigest }
func (plainTarLayer) Compressed() (io.ReadCloser, error)     { return nil, errNoDigest }
func (plainTarLayer) Size() (int64, error)                   { return 0, errNoDigest }
func (plainTarLayer) MediaType() (types.MediaType, error)    { return types.DockerLayer, nil }

// tarImage is a throw-away image whose layers are the given archives.
type tarImage struct {
	v1.Image
	layers []v1.Layer
}

func (t tarImage) Layers() ([]v1.Layer, error) { return t.layers, nil }

// archiveByteLimit is the largest expanded size accepted for one archive:
// CTRSP_ADD_MAX_BYTES if set (a positive integer), else maxArchiveBytes (2 GiB).
func archiveByteLimit() (int64, error) {
	if v := os.Getenv("CTRSP_ADD_MAX_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("CTRSP_ADD_MAX_BYTES=%q is not a positive number of bytes", v)
		}
		return n, nil
	}
	return maxArchiveBytes, nil
}

// limitReader fails (instead of returning EOF) when more than max bytes are read.
type limitReader struct {
	r    io.Reader
	left int64
	max  int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		// one more byte decides between "exactly max" and "too long"
		var b [1]byte
		if n, _ := l.r.Read(b[:]); n > 0 {
			return 0, fmt.Errorf("archive expands to more than %d bytes (limit against archive bombs; CTRSP_ADD_MAX_BYTES raises it)", l.max)
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// xzDictSize reads the LZMA2 dictionary size declared by the first block of an
// xz stream (stream header 12 bytes, then the block header). ok is false if the
// bytes are not an xz stream with an LZMA2 filter in its first block header.
func xzDictSize(head []byte) (size uint64, ok bool) {
	if len(head) < 17 || !bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}) {
		return 0, false
	}
	bh := head[12:]
	hdrLen := (int(bh[0]) + 1) * 4
	if bh[0] == 0 || hdrLen > len(bh) {
		return 0, false
	}
	flags := bh[1]
	i := 2
	varint := func() (uint64, bool) {
		var v uint64
		for n := 0; n < 9 && i < hdrLen; n++ {
			c := bh[i]
			i++
			v |= uint64(c&0x7f) << (7 * uint(n))
			if c&0x80 == 0 {
				return v, true
			}
		}
		return 0, false
	}
	if flags&0x40 != 0 { // compressed size
		if _, ok := varint(); !ok {
			return 0, false
		}
	}
	if flags&0x80 != 0 { // uncompressed size
		if _, ok := varint(); !ok {
			return 0, false
		}
	}
	for f := 0; f <= int(flags&3); f++ {
		id, ok1 := varint()
		n, ok2 := varint()
		if !ok1 || !ok2 || i+int(n) > hdrLen {
			return 0, false
		}
		if id == 0x21 && n == 1 { // LZMA2
			b := bh[i]
			if b > 40 {
				return 0, false
			}
			if b == 40 {
				return 0xFFFFFFFF, true
			}
			return uint64(2|(b&1)) << (b/2 + 11), true
		}
		i += int(n)
	}
	return 0, false
}

// extractToTemp streams the archive p through ONE pass into a private temp
// tar (removed by the caller): decompress, validate every header, re-emit it.
// With owner set the re-emitted entries are owned by uid:gid (--chown); pax
// GLOBAL headers (git archive, GitHub tarballs) are dropped. There is no
// intermediate copy of the decompressed data: disk use is about one expanded
// archive in TMPDIR, plus the output layer later.
func extractToTemp(p string, owner *[2]int) (name string, err error) {
	limit, err := archiveByteLimit()
	if err != nil {
		return "", err
	}
	r, c, _, err := openPlain(p)
	if err != nil {
		return "", err
	}
	defer c.Close()
	out, err := os.CreateTemp("", "cf-add-*.tar")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			out.Close()
			os.Remove(out.Name())
		}
	}()
	tr := tar.NewReader(&limitReader{r: r, left: limit, max: limit})
	tw := tar.NewWriter(out)
	v := &tarValidator{seen: map[string]byte{}, symlinks: map[string]bool{}}
	buf := make([]byte, 128<<10)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("not a valid tar stream: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // pax global header: applies nothing here and must not become a file
		}
		if err := v.check(h, limit); err != nil {
			return "", err
		}
		h.Mode &^= 0o7000 // setuid, setgid, sticky are cleared, as for context files (D-023, KD-017)
		if owner != nil {
			h.Uid, h.Gid, h.Uname, h.Gname = owner[0], owner[1], "", ""
		}
		if err := tw.WriteHeader(h); err != nil {
			return "", err
		}
		if _, err := io.CopyBuffer(tw, struct{ io.Reader }{tr}, buf); err != nil {
			return "", err
		}
	}
	if owner != nil && !v.sawRoot {
		// Docker chowns the destination directory it creates, but not directories that
		// exist only implicitly inside the archive: give the root an explicit entry.
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755, Uid: owner[0], Gid: owner[1]}); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	return out.Name(), out.Close()
}

// tarValidator rejects everything ADD must not extract: names that are absolute
// or contain "..", whiteout names, relative symlinks that climb out of the
// archive root, hard links to absolute/escaping/unknown/non-regular targets,
// entries below a symlink, device nodes, FIFOs and other special types, and
// archives over the entry-count or size limits. Absolute symlink TARGETS are
// allowed: they are looked up in the image at run time, never on the build
// host, and ctrsp never follows a symlink while building (rootfs tarballs use
// them; Docker stores them too).
type tarValidator struct {
	n        int
	total    int64
	seen     map[string]byte // clean name -> TypeReg (also for hard links to files), TypeDir, TypeSymlink
	symlinks map[string]bool
	sawRoot  bool
}

func (v *tarValidator) check(h *tar.Header, limit int64) error {
	if v.n++; v.n > maxArchiveEntries {
		return fmt.Errorf("more than %d entries (limit against archive bombs)", maxArchiveEntries)
	}
	if h.Size < 0 {
		return fmt.Errorf("entry %q has a negative size", h.Name)
	}
	if v.total += h.Size; v.total > limit {
		return fmt.Errorf("entries add up to more than %d bytes (limit against archive bombs; CTRSP_ADD_MAX_BYTES raises it)", limit)
	}
	name := h.Name
	if len(name) > maxArchiveName || strings.ContainsRune(name, 0) {
		return fmt.Errorf("entry name too long or containing NUL (%d bytes)", len(name))
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("entry %q has an absolute path (tar-slip)", name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return fmt.Errorf("entry %q contains '..' (tar-slip)", name)
		}
	}
	clean := strings.TrimPrefix(path.Clean("/"+name), "/")
	if clean == "" {
		v.sawRoot = true
	}
	if clean != "" && strings.Count(clean, "/")+1 > maxArchiveDepth {
		return fmt.Errorf("entry %q is nested more than %d directories deep (limit against archive bombs)", name, maxArchiveDepth)
	}
	// EVERY component, not only the last: a ".wh.x" directory above a file would be read as a
	// whiteout of x by anything that later treats the extracted tree as a layer
	for _, seg := range strings.Split(clean, "/") {
		if strings.HasPrefix(seg, ".wh.") {
			return fmt.Errorf("entry %q has a whiteout name (%q); ADD would not extract it as a file, and treating it as a deletion is not wired", name, seg)
		}
	}
	for p := path.Dir(clean); p != "." && p != ""; p = path.Dir(p) {
		if v.symlinks[p] {
			return fmt.Errorf("entry %q lies below the symlink %q (tar-slip)", name, p)
		}
	}
	kind := h.Typeflag
	switch h.Typeflag {
	case tar.TypeDir, tar.TypeReg:
	case tar.TypeSymlink:
		if err := checkSymlink(clean, h.Linkname); err != nil {
			return fmt.Errorf("entry %q: %w", name, err)
		}
		v.symlinks[clean] = true
	case tar.TypeLink:
		t := h.Linkname
		if strings.HasPrefix(t, "/") {
			return fmt.Errorf("entry %q: hard link to the absolute path %q (tar-slip)", name, t)
		}
		for _, seg := range strings.Split(t, "/") {
			if seg == ".." {
				return fmt.Errorf("entry %q: hard link target %q contains '..' (tar-slip)", name, t)
			}
		}
		k, ok := v.seen[strings.TrimPrefix(path.Clean("/"+t), "/")]
		switch {
		case !ok:
			return fmt.Errorf("entry %q: hard link target %q does not appear earlier in the archive", name, t)
		case k != tar.TypeReg:
			return fmt.Errorf("entry %q: hard link target %q is not a regular file", name, t)
		}
		kind = tar.TypeReg
	case tar.TypeChar, tar.TypeBlock:
		return fmt.Errorf("entry %q is a device node (refused)", name)
	case tar.TypeFifo:
		return fmt.Errorf("entry %q is a FIFO (refused)", name)
	default:
		return fmt.Errorf("entry %q has the unsupported tar type %q (sparse files and vendor extensions are not wired)", name, string(rune(h.Typeflag)))
	}
	v.seen[clean] = kind
	return nil
}

// checkSymlink refuses a relative target that climbs above the archive root
// (resolved lexically from the directory holding the link) and empty targets.
func checkSymlink(clean, target string) error {
	if target == "" {
		return fmt.Errorf("symlink with an empty target")
	}
	if strings.ContainsRune(target, 0) {
		return fmt.Errorf("symlink target contains NUL")
	}
	if strings.HasPrefix(target, "/") {
		return nil
	}
	depth := 0
	if d := path.Dir(clean); d != "." {
		depth = strings.Count(d, "/") + 1
	}
	for _, seg := range strings.Split(target, "/") {
		switch seg {
		case "", ".":
		case "..":
			if depth--; depth < 0 {
				return fmt.Errorf("symlink target %q escapes the extraction directory (tar-slip)", target)
			}
		default:
			depth++
		}
	}
	return nil
}
