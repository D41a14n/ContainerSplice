package image

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// FileSpec is one COPY-like instruction.
type FileSpec struct {
	// Src is a local file, symlink or directory. A directory contributes its
	// contents (not the directory itself) under Dest, like Dockerfile COPY.
	// Symlinks are stored as symlinks, never followed.
	Src string
	// Dest is the absolute path inside the image (relative paths are taken
	// from "/"). A trailing "/" on a file Src means "into this directory".
	// Paths containing ".." are rejected.
	Dest string
	// Mode is applied to regular files from this spec when ModeSet is true or
	// Mode is non-zero. It carries Go's ModeSetuid/ModeSetgid/ModeSticky for
	// the special bits (4755, 2755, 1777); ModeSet makes Mode == 0 (--chmod=000)
	// representable. Without it the source mode is preserved (see
	// AppendOptions.NormalizeModes).
	Mode    fs.FileMode
	ModeSet bool
	// DirMode / DirModeSet are the same for directories from this spec
	// (Docker applies --chmod to directories too). Without them the source
	// directory mode is preserved. Symlinks are stored verbatim (target never
	// followed or validated) with mode 0777.
	DirMode    fs.FileMode
	DirModeSet bool
	// Mkdir makes this spec a single empty directory entry at Dest (Src is
	// ignored), owned by UID:GID with DirMode (default 0755): the engine half
	// of WORKDIR. It needs AppendOptions.InspectBase unless the base is empty,
	// because it must not touch a directory that already exists in the base. If
	// nothing remains to add, AppendFiles returns the base unchanged.
	Mkdir bool
	// Replace, with Mkdir, emits the directory even when it already exists in
	// the base, replacing its mode and owner (COPY --parents copies the context's
	// parent directories this way, as Docker does). It needs no InspectBase;
	// with InspectBase a file or symlink in the base at that path still fails,
	// without it (--no-inspect-base) that check is lost, as for every directory
	// entry in that mode.
	// If Src is set and DirMode is not, the mode is that of the directory Src
	// (0755 with NormalizeModes).
	// Parents created above it get createdDirMode of this spec.
	Replace bool
	// UID and GID own every entry from this spec (explicit, default 0:0).
	UID, GID int
	// Exclude, if set, is asked about every entry found below a directory Src
	// (rel is slash-separated and relative to Src). Excluded entries are not
	// added; their children are still visited unless PruneExcluded is set, so
	// a later "re-include" rule can bring a child back (implicit parent
	// directories are then created as usual).
	Exclude func(rel string) bool
	// PruneExcluded skips the whole subtree of an excluded directory.
	PruneExcluded bool
}

// AppendOptions tune layer creation.
type AppendOptions struct {
	// Epoch is the mtime (Unix seconds) of every tar entry and the layer's
	// history timestamp. Use DefaultEpoch for SOURCE_DATE_EPOCH or 0.
	Epoch int64
	// Comment is stored in the image history (created_by). Optional.
	Comment string
	// GzipLevel is the compress/gzip level, 1..9 or gzip.DefaultCompression.
	// 0 means gzip.BestSpeed (1): the same choice as go-containerregistry's
	// tarball package; it is several times faster than level 6 for a few
	// percent larger layers (D-016). Level changes the blob digest, not the
	// diffID.
	GzipLevel int
	// NormalizeModes (strict/determinism mode) replaces source permissions by
	// 0644/0755 for files (0755 if any execute bit is set) and 0755 for
	// directories. The default preserves the source mode bits like Docker's
	// COPY (D-021). On Windows hosts the source mode is synthetic (the
	// execute bit is undetectable), so normalisation is always used there.
	NormalizeModes bool
	// Link builds the layer as if the base were empty, as BuildKit does for
	// COPY --link: every implicit parent and destination directory is emitted
	// (0755 or the created-directory mode, the spec's owner) and replaces a base
	// directory of the same name. The base is not inspected, so the checks for a
	// file or symlink in the base on the way to an entry are skipped on purpose:
	// Docker's --link layer does not see the base either (checked in the review
	// of PR #249: a file over the base /etc and a path through /var/run give
	// Docker's image).
	Link bool
	// InspectBase streams the base layers' tar headers (top layer first,
	// whiteouts honoured) so the engine knows which destination directories
	// already exist. It reads and decompresses base layers, so it is OFF by
	// default. See the D-021 rules in AppendFiles.
	InspectBase bool
	// AutoInspect (D-036): when InspectBase is false and this COPY would CREATE
	// directories whose owner or mode Docker sets (--chown/--chmod on implicit
	// parents or on the destination directory), inspect the base for THIS layer
	// anyway, because without it those directories would silently be root:root
	// 0755 (or would overwrite an existing base directory). OnAutoInspect, if
	// set, is called once when that happens (the caller prints the note).
	AutoInspect bool
	// NoteOnly evaluates the same trigger but does NOT inspect; OnAutoInspect is
	// called instead (for --no-inspect-base: the caller says what is lost).
	NoteOnly      bool
	OnAutoInspect func()
	// KnownDirs are directories (names without leading "/") that earlier steps
	// of the same stage created and that are not visible as entries of the
	// layers in the base inspection (WORKDIR in the default mode, parents that
	// were not emitted): they count as existing. AppendFiles adds the
	// directories of its own layer to the map.
	KnownDirs map[string]bool
}

// DefaultEpoch returns SOURCE_DATE_EPOCH if set and valid, else 0.
func DefaultEpoch() int64 {
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

type entry struct {
	name     string // image path without leading "/"
	typ      byte
	mode     int64
	uid, gid int
	link     string
	src      string // local file for regular files
	size     int64
	root     bool // destination root directory of a directory source
	explicit bool // root dir whose mode/owner the user asked for
	// creation attributes of the directories that must be created ABOVE this
	// entry (implicit parents), from its spec (D-027)
	pmode      int64
	puid, pgid int
	mkdir      bool // Mkdir spec
	replace    bool // Mkdir spec that overwrites an existing base directory
}

// AppendFiles adds ONE layer holding all specs on top of base and returns the
// new image. The layer is deterministic: entries sorted by path, fixed mtime,
// explicit owners, GNU tar format with no PAX records, no user/group names,
// fixed gzip level. Later specs override earlier ones on the same path.
//
// DIRECTORY RULES (D-021). The engine never overwrites metadata of a base
// directory it cannot see:
//   - empty base (scratch): missing parent directories are emitted (root:root
//     0755) and so is every destination directory;
//   - non-empty base, InspectBase=false: implicit parent directories are NOT
//     emitted (the extractor creates them root:root 0755, as Docker does); the
//     destination root directory of a directory source is emitted only when the
//     spec explicitly sets DirMode/UID/GID; Mkdir specs fail loudly;
//   - non-empty base, InspectBase=true: parents, destination directories and
//     Mkdir directories are emitted only if absent in the base (Mkdir+Replace
//     directories always are); a destination
//     that is a symlink or file in the base, a file replacing a base directory,
//     or an entry below a base symlink/file fails loudly.
//
// OWNERSHIP: the layer is spooled to a temp file (cf-layer-*.tar.gz in
// os.TempDir) that lives until the caller calls Release on the final image,
// after Push/WriteLayout. There is no finalizer; forgetting Release leaks the
// file. Release is safe to call more than once.
func AppendFiles(base v1.Image, specs []FileSpec, opts AppendOptions) (v1.Image, error) {
	if len(specs) == 0 {
		return nil, fmt.Errorf("no files to add")
	}
	entries := map[string]*entry{}
	norm := opts.NormalizeModes || runtime.GOOS == "windows"
	for _, s := range specs {
		if err := collect(entries, s, norm); err != nil {
			return nil, fmt.Errorf("%s -> %s: %w", s.Src, s.Dest, err)
		}
	}
	if err := resolveDirs(base, entries, opts); err != nil {
		return nil, err
	}
	if opts.KnownDirs != nil {
		for n, e := range entries {
			if e.typ == tar.TypeDir {
				opts.KnownDirs[n] = true
			}
			for p := path.Dir(n); p != "."; p = path.Dir(p) {
				opts.KnownDirs[p] = true
			}
		}
	}
	if len(entries) == 0 {
		for _, s := range specs {
			if !s.Mkdir {
				return nil, fmt.Errorf("nothing to add: the sources are empty directories whose destination directory is not emitted (see D-021)")
			}
		}
		return base, nil // every requested directory already exists in the base
	}
	// no entry may sit below a symlink or a non-directory from this layer
	for n := range entries {
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			if pe, ok := entries[p]; ok && pe.typ != tar.TypeDir {
				return nil, fmt.Errorf("%q lies below %q which is not a directory", n, p)
			}
		}
	}
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)

	level := opts.GzipLevel
	if level == 0 {
		level = gzip.BestSpeed
	}
	mt := time.Unix(opts.Epoch, 0).UTC()
	// The uncompressed tar (diffID) is toolchain-independent. The gzip blob is
	// written with Go's compress/gzip again (D-141, replacing D-139): its digest
	// depends on the gzip level and on the Go version ctrsp is built with, which
	// the release pins; a new ctrsp version changes every digest anyway.
	layer, err := buildLayer(names, entries, mt, level)
	if err != nil {
		return nil, err
	}
	layer.mt = layerMediaType(base)
	by := opts.Comment
	if by == "" {
		by = "containersplice COPY"
	}
	out, err := mutate.Append(base, mutate.Addendum{
		Layer:   layer,
		History: v1.History{Created: v1.Time{Time: mt}, CreatedBy: by},
	})
	if err != nil {
		os.Remove(layer.path)
		return nil, err
	}
	return out, nil
}

// cleanDest validates and normalizes an image path to "a/b/c" (no leading slash).
func cleanDest(d string) (string, error) {
	if d == "" || strings.ContainsRune(d, 0) {
		return "", fmt.Errorf("invalid destination %q", d)
	}
	d = strings.ReplaceAll(d, "\\", "/")
	for _, seg := range strings.Split(d, "/") {
		if seg == ".." {
			return "", fmt.Errorf("destination %q contains '..'", d)
		}
	}
	return strings.TrimPrefix(path.Clean("/"+d), "/"), nil
}

func collect(entries map[string]*entry, s FileSpec, norm bool) error {
	dest, err := cleanDest(s.Dest)
	if err != nil {
		return err
	}
	if s.Mkdir {
		if dest == "" {
			return fmt.Errorf("cannot replace the image root")
		}
		e := &entry{name: dest, typ: tar.TypeDir, uid: s.UID, gid: s.GID, mode: 0o755, mkdir: true, replace: s.Replace,
			pmode: createdDirMode(FileSpec{}, true), puid: s.UID, pgid: s.GID}
		if s.Replace {
			e.pmode = createdDirMode(s, true)
			if s.Src != "" && !(s.DirModeSet || s.DirMode != 0) && !norm {
				st, err := os.Stat(s.Src)
				if err != nil {
					return err
				}
				if !st.IsDir() {
					return fmt.Errorf("%s is not a directory", s.Src)
				}
				e.mode = tarMode(st.Mode() &^ specialBits)
			}
		}
		if s.DirModeSet || s.DirMode != 0 {
			e.mode = tarMode(s.DirMode)
		}
		entries[dest] = e
		return nil
	}
	st, err := os.Lstat(s.Src)
	if err != nil {
		return err
	}
	intoDir := strings.HasSuffix(strings.ReplaceAll(s.Dest, "\\", "/"), "/")
	if !st.IsDir() {
		if intoDir || dest == "" {
			dest = path.Join(dest, filepath.Base(s.Src))
		}
		return add(entries, s, norm, dest, s.Src, st)
	}
	if dest != "" {
		if err := add(entries, s, norm, dest, s.Src, st); err != nil {
			return err
		}
		r := entries[dest]
		r.root = true
		r.explicit = s.DirModeSet || s.DirMode != 0 || s.UID != 0 || s.GID != 0
		// the destination directory is created by the COPY: it never takes the
		// source directory's mode (D-027, measured: bench/probes/chmod-dir)
		r.mode = createdDirMode(s, false)
	}
	return filepath.WalkDir(s.Src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.Src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if s.Exclude != nil && s.Exclude(filepath.ToSlash(rel)) {
			if d.IsDir() && s.PruneExcluded {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info() // Lstat semantics: symlinks are not followed
		if err != nil {
			return err
		}
		return add(entries, s, norm, path.Join(dest, filepath.ToSlash(rel)), p, info)
	})
}

func add(entries map[string]*entry, s FileSpec, norm bool, dest, src string, info fs.FileInfo) error {
	if dest == "" {
		return fmt.Errorf("cannot replace the image root with a file")
	}
	// A path component ".wh.*" is a whiteout for every layer applier: it would delete (".wh.x") or hide
	// (".wh..wh..opq") files of the lower layers instead of adding one (finding S-1, SECURITY-HARDENING.md).
	for _, seg := range strings.Split(dest, "/") {
		if strings.HasPrefix(seg, ".wh.") {
			return fmt.Errorf("%s: the name %q starts with .wh., which container runtimes read as a whiteout (a deletion in the lower layers); refusing to put it in a layer", src, seg)
		}
	}
	e := &entry{name: dest, uid: s.UID, gid: s.GID, src: src, pmode: createdDirMode(s, true), puid: s.UID, pgid: s.GID}
	switch m := info.Mode(); {
	case m&fs.ModeSymlink != 0:
		t, err := os.Readlink(src)
		if err != nil {
			return err
		}
		e.typ, e.link, e.mode = tar.TypeSymlink, filepath.ToSlash(t), 0o777
	case m.IsDir():
		e.typ, e.mode = tar.TypeDir, 0o755
		if !norm {
			e.mode = tarMode(m &^ specialBits)
		}
	case m.IsRegular():
		e.typ, e.size, e.mode = tar.TypeReg, info.Size(), 0o644
		switch {
		case !norm:
			e.mode = tarMode(m &^ specialBits) // D-023: context setuid/setgid/sticky are cleared
		case m.Perm()&0o111 != 0:
			e.mode = 0o755
		}
	default:
		return fmt.Errorf("%s: unsupported file type %v", src, m.Type())
	}
	switch {
	case e.typ == tar.TypeReg && (s.ModeSet || s.Mode != 0):
		e.mode = tarMode(s.Mode)
	case e.typ == tar.TypeDir && (s.DirModeSet || s.DirMode != 0):
		e.mode = tarMode(s.DirMode)
	}
	entries[dest] = e
	return nil
}

// createdDirMode is the mode of a directory that COPY creates ABOVE the copied
// content: implicit parents and the created destination directory of a
// directory COPY. Measured on Docker 29.1.3 (bench/probes/chmod-dir and
// chmod-dir-2, D-027): without --chmod 0755; with --chmod M it is
// M & 0777 & ^022 (only group/other write and the special bits are cleared).
// KD-011 (intentional): when that leaves NO owner bits (M & 0700 == 0: 0000,
// 0007, 0020, 0070 ...) the directory stays 0755, because Docker's result is an
// unusable directory. The parent argument is kept for callers; both kinds follow
// the same rule.
func createdDirMode(s FileSpec, parent bool) int64 {
	_ = parent
	if !(s.DirModeSet || s.DirMode != 0) {
		return 0o755
	}
	m := int64(s.DirMode.Perm()) &^ 0o022
	if m&0o700 == 0 {
		return 0o755
	}
	return m
}
