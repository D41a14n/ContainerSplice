package image

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// This file implements COPY --from=<earlier stage> without any real
// filesystem: the stage image is read as a stream of layers, the layers are
// merged into an in-memory INDEX (metadata only, never file contents), the
// requested paths are selected from that index, and a new layer is streamed
// out. File contents go through a bounded copy buffer and a temp spool
// directory, so memory use is proportional to the number of files, not to
// their size.
//
// Merge rules (the OCI image-spec layer application rules):
//   - ".wh.<name>" removes <name> (and everything below it) from LOWER layers;
//   - ".wh..wh..opq" in a directory removes everything below that directory from
//     LOWER layers (the directory itself and entries of the same layer stay);
//   - a non-directory that replaces a directory removes the directory's content;
//   - a directory that replaces a non-directory just replaces it;
//   - a directory that replaces a directory merges (children are kept);
//   - hard links are resolved at the moment their layer is applied;
//   - entries whose parent directory is missing get an implicit 0755 root dir;
//   - other ".wh..wh.*" names (AUFS metadata) are ignored, as container runtimes do.
//
// Anything outside that model fails loudly when (and only when) it is selected:
// device nodes, FIFOs, sparse files, extended attributes / ACLs, hard links
// whose target is missing, entries below a symlink or a non-directory.

const (
	whPrefix = ".wh."
	whOpaque = ".wh..wh..opq"
	// maxSymlinkHops bounds symlink resolution (Linux uses 40).
	maxSymlinkHops = 40
	// maxLayerName bounds a layer entry name (Linux PATH_MAX). ensureParents
	// builds every ancestor of a name as its own map key, so memory and time are
	// quadratic in the name length: an 80 KB name cost 1.6 GB (finding S-4).
	maxLayerName = 4096
)

// viewEntry is one path of the merged filesystem.
type viewEntry struct {
	name     string // image path without leading "/" ("" is the root)
	typ      byte   // tar.TypeReg, TypeDir, TypeSymlink or TypeLink (hard link)
	mode     int64  // permission bits incl. setuid/setgid/sticky
	uid, gid int
	size     int64
	link     string     // symlink target, verbatim
	layer    int        // layer holding the content
	seq      int        // ordinal of the tar header inside that layer
	ref      *viewEntry // hard link: the regular file entry that owns the content
	bad      string     // non-empty: cannot be copied exactly; reported if selected
	implicit bool       // created only because a child needed a parent
}

// View is the merged filesystem of an image: base layers plus added layers,
// with whiteouts, opaque directories and overwrites applied. It never touches
// the host filesystem. A View is read-only after NewView and may be reused for
// several COPY --from steps.
type View struct {
	layers []v1.Layer
	ents   map[string]*viewEntry
	sorted []string // all names, lexicographic (ancestors sort before descendants)
}

// NewView indexes every layer of img. Layer contents are decompressed and
// scanned once; only headers are kept.
func NewView(img v1.Image) (*View, error) {
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	v := &View{layers: layers, ents: map[string]*viewEntry{"": {name: "", typ: tar.TypeDir, mode: 0o755, implicit: true}}}
	for i, l := range layers {
		if err := v.indexLayer(i, l); err != nil {
			return nil, fmt.Errorf("layer %d: %w", i, err)
		}
	}
	v.sorted = make([]string, 0, len(v.ents))
	for n := range v.ents {
		v.sorted = append(v.sorted, n)
	}
	sort.Strings(v.sorted)
	return v, nil
}

// cleanLayerName normalizes a tar entry name to an image path without a
// leading slash. ".." segments are rejected: a hostile layer must not be able
// to name anything outside the view.
func cleanLayerName(n string) (string, error) {
	if len(n) > maxLayerName {
		return "", fmt.Errorf("entry name of %d bytes is longer than %d", len(n), maxLayerName)
	}
	if strings.ContainsRune(n, 0) {
		return "", fmt.Errorf("entry name %q contains NUL", n)
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", fmt.Errorf("entry name %q contains '..'", n)
		}
	}
	return strings.TrimPrefix(path.Clean("/"+n), "/"), nil
}

func parentOf(n string) string {
	i := strings.LastIndexByte(n, '/')
	if i < 0 {
		return ""
	}
	return n[:i]
}

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func paxProblem(h *tar.Header) string {
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "SCHILY.xattr.") || strings.HasPrefix(k, "LIBARCHIVE.xattr.") || strings.HasPrefix(k, "SCHILY.acl.") {
			return fmt.Sprintf("extended attribute or ACL %q cannot be copied (not wired)", k)
		}
	}
	return ""
}

func (v *View) indexLayer(idx int, l v1.Layer) error {
	rc, err := openLayer(l)
	if err != nil {
		return err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)

	local := map[string]*viewEntry{}
	var links []*viewEntry // hard links, in tar order
	linkTarget := map[*viewEntry]string{}
	whole := map[string]bool{} // remove the path and everything below it from lower layers
	desc := map[string]bool{}  // remove only what is below it from lower layers
	seq := -1
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		seq++
		name, err := cleanLayerName(h.Name)
		if err != nil {
			return err
		}
		if name != "" {
			base := path.Base(name)
			if base == whOpaque {
				desc[parentOf(name)] = true
				continue
			}
			if strings.HasPrefix(base, whPrefix+".wh.") {
				continue // AUFS metadata
			}
			if strings.HasPrefix(base, whPrefix) {
				rest := strings.TrimPrefix(base, whPrefix)
				if rest == "" {
					return fmt.Errorf("invalid whiteout name %q", h.Name)
				}
				whole[joinPath(parentOf(name), rest)] = true
				continue
			}
		}
		e := &viewEntry{name: name, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid, layer: idx, seq: seq, bad: paxProblem(h)}
		switch h.Typeflag {
		case tar.TypeDir:
			e.typ = tar.TypeDir
		case tar.TypeReg:
			e.typ, e.size = tar.TypeReg, h.Size
		case tar.TypeSymlink:
			e.typ, e.link, e.mode = tar.TypeSymlink, h.Linkname, 0o777
		case tar.TypeLink:
			t, err := cleanLayerName(h.Linkname)
			if err != nil {
				return err
			}
			e.typ = tar.TypeLink
			linkTarget[e] = t
		default:
			e.typ = h.Typeflag
			if e.bad == "" {
				e.bad = fmt.Sprintf("unsupported tar entry type %q (device, FIFO, sparse or similar) cannot be copied (not wired)", string(rune(h.Typeflag)))
			}
		}
		if name == "" && e.typ != tar.TypeDir {
			return fmt.Errorf("the image root is replaced by a non-directory")
		}
		if e.typ == tar.TypeLink {
			links = append(links, e)
			local[name] = e // a later entry of the same name wins
			continue
		}
		local[name] = e
	}

	// A path replaced by a different kind must lose its old content. Decide
	// against the state BEFORE this layer, so the layer's own entries survive.
	for n, e := range local {
		if old := v.ents[n]; old != nil && old.typ == tar.TypeDir && e.typ != tar.TypeDir {
			desc[n] = true
		}
	}
	if len(whole) > 0 || len(desc) > 0 {
		for k := range v.ents {
			if k == "" {
				continue
			}
			if whole[k] {
				delete(v.ents, k)
				continue
			}
			for p := parentOf(k); ; p = parentOf(p) {
				if whole[p] || desc[p] {
					delete(v.ents, k)
					break
				}
				if p == "" {
					break
				}
			}
		}
	}

	names := make([]string, 0, len(local))
	for n := range local {
		names = append(names, n)
	}
	sort.Strings(names) // ancestors before descendants
	insert := func(e *viewEntry) error {
		if e.name != "" {
			if err := v.ensureParents(e.name, idx); err != nil && e.bad == "" {
				// kept in the index but inert: it can only be reached by copying
				// the whole root, and then the copy fails loudly
				e.bad = err.Error()
			}
		}
		v.ents[e.name] = e
		return nil
	}
	for _, n := range names {
		if e := local[n]; e.typ != tar.TypeLink {
			if err := insert(e); err != nil {
				return err
			}
		}
	}
	for _, e := range links { // tar order: a link may point to an earlier link
		if local[e.name] != e {
			continue
		}
		t := v.ents[linkTarget[e]]
		switch {
		case t == nil:
			e.bad = fmt.Sprintf("hard link target %q does not exist", linkTarget[e])
		case t.typ == tar.TypeLink && t.ref != nil:
			t = t.ref
			fallthrough
		case t.typ == tar.TypeReg:
			e.ref, e.mode, e.uid, e.gid, e.size = t, t.mode, t.uid, t.gid, t.size
			if t.bad != "" && e.bad == "" {
				e.bad = t.bad
			}
		default:
			e.bad = fmt.Sprintf("hard link target %q is not a regular file", linkTarget[e])
		}
		if err := insert(e); err != nil {
			return err
		}
	}
	return nil
}

// ensureParents makes sure every ancestor of name is a directory in the view,
// creating implicit 0755 root directories for missing ones.
func (v *View) ensureParents(name string, layer int) error {
	// Walk up from the deepest ancestor to the first one that exists: only the missing
	// ancestors are created, and nothing is concatenated (parentOf slices the name), so one
	// entry costs O(depth), not O(depth^2) as the old top-down rebuild did.
	var missing []string
	for p := parentOf(name); p != ""; p = parentOf(p) {
		e := v.ents[p]
		if e == nil {
			missing = append(missing, p)
			continue
		}
		if e.typ != tar.TypeDir {
			return fmt.Errorf("%q lies below %q, which is not a directory (entries below a symlink or file are not supported)", name, p)
		}
		break
	}
	for _, p := range missing {
		v.ents[p] = &viewEntry{name: p, typ: tar.TypeDir, mode: 0o755, layer: layer, implicit: true}
	}
	return nil
}

func splitPath(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" && s != "." {
			out = append(out, s)
		}
	}
	return out
}

// lookup resolves p inside the view, following every symlink including the
// last component, as COPY does for its sources. Absolute symlink targets
// restart at the view root and ".." never leaves it, so nothing outside the
// view can be reached. It returns the resolved path and its entry.
func (v *View) lookup(p string) (string, *viewEntry, error) {
	queue := splitPath(p)
	cur := ""
	hops := 0
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == ".." {
			cur = parentOf(cur)
			continue
		}
		cand := joinPath(cur, c)
		e := v.ents[cand]
		if e == nil {
			return "", nil, fmt.Errorf("%q not found in the source stage", p)
		}
		if e.typ == tar.TypeSymlink {
			if hops++; hops > maxSymlinkHops {
				return "", nil, fmt.Errorf("%q: too many levels of symbolic links", p)
			}
			if e.link == "" {
				return "", nil, fmt.Errorf("%q: empty symlink target at %q", p, cand)
			}
			if strings.HasPrefix(e.link, "/") {
				cur = ""
			}
			queue = append(splitPath(e.link), queue...)
			continue
		}
		if len(queue) > 0 && e.typ != tar.TypeDir {
			return "", nil, fmt.Errorf("%q: %q is not a directory in the source stage", p, cand)
		}
		cur = cand
	}
	return cur, v.ents[cur], nil
}

// descendants returns the names below dir ("" is the root) in sorted order.
func (v *View) descendants(dir string) []string {
	prefix := dir + "/"
	start := 0
	if dir == "" {
		prefix = ""
		start = 1 // skip the root itself, which sorts first
	} else {
		start = sort.SearchStrings(v.sorted, prefix)
	}
	end := start
	for end < len(v.sorted) && strings.HasPrefix(v.sorted[end], prefix) {
		end++
	}
	return v.sorted[start:end]
}

// FromSpec is one source of a COPY --from step.
type FromSpec struct {
	// Src is a path inside the source stage's final filesystem: absolute or
	// relative to its root, no wildcards. It is cleaned lexically (".."
	// cannot climb above the root), then resolved with symlink evaluation
	// confined to the view. A directory contributes its contents; a symlink
	// found inside a copied directory is stored as a symlink, never followed.
	Src string
	// Dest is the absolute path inside the new image. For a file source it is
	// the file path, or the target directory if IntoDir is set; for a
	// directory source it is the directory that receives the contents.
	Dest string
	// IntoDir: a file source goes to Dest/<base name of Src as written>.
	IntoDir bool
}

// FromOptions tune AppendFrom.
type FromOptions struct {
	Epoch     int64  // mtime of every entry and the history timestamp
	Comment   string // history created_by
	GzipLevel int    // 0 = gzip.BestSpeed, as AppendOptions
	// Owner, if non-nil, replaces uid:gid of every copied entry (--chown).
	// Without it the source's owners are kept.
	Owner *[2]int
	// Mode, if non-zero, replaces the permission bits of copied regular
	// files (--chmod). It is refused when a directory is copied. Without it
	// the source's modes (including setuid/setgid/sticky) are kept.
	Mode fs.FileMode

	// InspectBase streams the base layers' tar headers (see AppendOptions) so
	// the implicit parent directories and the destination directory of a
	// directory source are emitted exactly when they are absent in the base.
	// Without it, over a non-empty base, they are not emitted at all.
	InspectBase bool
	// AutoInspect / OnAutoInspect: as AppendOptions (D-036), for --chown on
	// created parents and destination directories.
	AutoInspect   bool
	NoteOnly      bool
	OnAutoInspect func()
	// OwnedDirs: the caller applied --chown to the copied entries itself (ADD of
	// an archive), so the directories created above them count as owned for the
	// trigger although Owner is nil.
	OwnedDirs bool
	// KnownDirs: as AppendOptions.KnownDirs.
	KnownDirs map[string]bool
	// Link: as AppendOptions.Link (COPY/ADD --link): directories are emitted as
	// over an empty base and replace base directories of the same name.
	Link bool
	// AboveDest / AboveOwner: when Owner is nil (ADD of an archive, whose
	// entries were chowned during extraction), directories the engine creates at
	// AboveDest or above it get AboveOwner. Implicit directories inside the
	// archive keep root:root. Used for ADD --link --chown (measured, PR #249).
	AboveDest  string
	AboveOwner *[2]int

	// keepBaseDirs is set by AppendFrom over a non-empty base: directory
	// entries the engine cannot see in the base are not emitted (D-021), i.e.
	// no implicit parents and no destination root directory entry unless
	// --chown asks for it.
	keepBaseDirs bool
}

type outEnt struct {
	name     string
	typ      byte
	mode     int64
	uid, gid int
	link     string
	size     int64
	src      *viewEntry // regular file whose bytes are copied
	root     bool       // destination directory of a directory source
	orig     *viewEntry // the selected source entry (a hard link name or the file itself)
	spool    string
}

func cleanImagePath(d string) (string, error) {
	if strings.ContainsRune(d, 0) {
		return "", fmt.Errorf("invalid destination %q", d)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(d, "\\", "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("destination %q contains '..'", d)
		}
	}
	return strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(d, "\\", "/")), "/"), nil
}

// AppendFrom adds ONE layer on top of base holding the selected paths of v.
// The layer is deterministic: entries sorted by path, fixed mtime, no user or
// group names, GNU tar format, fixed gzip level. Hard links among the copied
// entries are kept as hard links. Like AppendFiles, the layer lives in a temp
// file that Release (or ReleaseExcept) removes.
func AppendFrom(base v1.Image, v *View, specs []FromSpec, opts FromOptions) (v1.Image, error) {
	if len(specs) == 0 {
		return nil, fmt.Errorf("no files to add")
	}
	out := map[string]*outEnt{}
	if bl, err := base.Layers(); err != nil {
		return nil, err
	} else if len(bl) > 0 && !opts.Link {
		opts.keepBaseDirs = true // D-021: never overwrite base directories we cannot see
	}
	if opts.keepBaseDirs && !opts.InspectBase && (opts.AutoInspect || opts.NoteOnly) && (opts.OwnedDirs || opts.Owner != nil && (opts.Owner[0] != 0 || opts.Owner[1] != 0) || createdDirMode(FileSpec{DirMode: opts.Mode}, true) != 0o755) {
		for _, s := range specs {
			d, err := cleanImagePath(s.Dest)
			if err != nil {
				continue
			}
			top := d // a directory destination: the directory itself may be created
			if !s.IntoDir {
				top = path.Dir(d)
			}
			if top != "" && top != "." && !opts.KnownDirs[top] {
				if opts.OnAutoInspect != nil {
					opts.OnAutoInspect()
				}
				if opts.AutoInspect {
					opts.InspectBase = true
				}
				break
			}
		}
	}
	for _, s := range specs {
		if err := v.collectFrom(out, s, opts); err != nil {
			return nil, fmt.Errorf("%s -> %s: %w", s.Src, s.Dest, err)
		}
	}
	if opts.keepBaseDirs && opts.InspectBase {
		if err := resolveFromDirs(base, out, opts); err != nil {
			return nil, fmt.Errorf("inspect base: %w", err)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("nothing to add: the sources are empty directories whose destination directory already exists in the base")
	}
	if opts.KnownDirs != nil {
		for n, e := range out {
			if e.typ == tar.TypeDir {
				opts.KnownDirs[n] = true
			}
			for p := path.Dir(n); p != "."; p = path.Dir(p) {
				opts.KnownDirs[p] = true
			}
		}
	}
	for _, e := range snapshotOut(out) {
		if opts.keepBaseDirs {
			break
		}
		for p := path.Dir(e.name); p != "."; p = path.Dir(p) {
			if _, ok := out[p]; !ok {
				out[p] = newParentDir(p, opts)
			}
		}
	}
	for n := range out {
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			if pe, ok := out[p]; ok && pe.typ != tar.TypeDir {
				return nil, fmt.Errorf("%q lies below %q which is not a directory", n, p)
			}
		}
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	sort.Strings(names)

	// Hard links: the first (sorted) name of an inode keeps the content, the
	// others become links to it, but only when they were DIFFERENT names in the
	// source (a hard link pair there). The same source entry selected twice
	// (COPY a /x, COPY a /y in one spec set) yields independent copies, as
	// Docker's COPY does, never a link between the destinations.
	type firstEnt struct {
		name string
		orig *viewEntry
	}
	first := map[*viewEntry]firstEnt{}
	for _, n := range names {
		e := out[n]
		if e.typ != tar.TypeReg || e.src == nil {
			continue
		}
		if f, ok := first[e.src]; !ok {
			first[e.src] = firstEnt{n, e.orig}
		} else if f.orig != e.orig {
			e.typ, e.link, e.size, e.src = tar.TypeLink, f.name, 0, nil
		}
	}

	spoolDir, err := os.MkdirTemp("", "cf-copyfrom-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(spoolDir)
	if err := v.spool(spoolDir, names, out); err != nil {
		return nil, err
	}

	level := opts.GzipLevel
	if level == 0 {
		level = gzip.BestSpeed
	}
	mt := time.Unix(opts.Epoch, 0).UTC()
	layer, err := writeFromLayer(names, out, mt, level)
	if err != nil {
		return nil, err
	}
	layer.mt = layerMediaType(base) // same rule as AppendFiles: never a Docker layer type inside an OCI manifest
	by := opts.Comment
	if by == "" {
		by = "containersplice COPY --from"
	}
	img, err := mutate.Append(base, mutate.Addendum{
		Layer:   layer,
		History: v1.History{Created: v1.Time{Time: mt}, CreatedBy: by},
	})
	if err != nil {
		os.Remove(layer.path)
		return nil, err
	}
	return img, nil
}

func snapshotOut(m map[string]*outEnt) []*outEnt {
	s := make([]*outEnt, 0, len(m))
	for _, e := range m {
		s = append(s, e)
	}
	return s
}

func (v *View) collectFrom(out map[string]*outEnt, s FromSpec, opts FromOptions) error {
	dest, err := cleanImagePath(s.Dest)
	if err != nil {
		return err
	}
	clean := path.Clean("/" + strings.ReplaceAll(s.Src, "\\", "/")) // lexical: ".." cannot climb above the root
	real, e, err := v.lookup(clean)
	if err != nil {
		return err
	}
	if e.typ != tar.TypeDir {
		name := dest
		if s.IntoDir || dest == "" {
			name = joinPath(dest, path.Base(clean))
		}
		return v.addOut(out, name, e, opts)
	}
	if opts.Mode != 0 {
		return fmt.Errorf("--chmod with a directory source is not wired yet")
	}
	if dest != "" && !(opts.keepBaseDirs && !opts.InspectBase && opts.Owner == nil) {
		if err := v.addOut(out, dest, e, opts); err != nil {
			return err
		}
		out[dest].root = true
		// the destination directory is created by the COPY: it takes neither the
		// source directory's mode nor a --chmod special bit (D-027); --chown applies
		out[dest].mode = 0o755
	}
	for _, n := range v.descendants(real) {
		rel := strings.TrimPrefix(n, real)
		rel = strings.TrimPrefix(rel, "/")
		if err := v.addOut(out, joinPath(dest, rel), v.ents[n], opts); err != nil {
			return err
		}
	}
	return nil
}

func (v *View) addOut(out map[string]*outEnt, dest string, e *viewEntry, opts FromOptions) error {
	if dest == "" {
		return fmt.Errorf("cannot replace the image root with a file")
	}
	if e.bad != "" {
		return fmt.Errorf("%s: %s", "/"+e.name, e.bad)
	}
	o := &outEnt{name: dest, typ: e.typ, mode: e.mode, uid: e.uid, gid: e.gid, orig: e}
	switch e.typ {
	case tar.TypeSymlink:
		o.link, o.mode = e.link, 0o777
	case tar.TypeDir:
	case tar.TypeReg:
		o.size, o.src = e.size, e
	case tar.TypeLink:
		o.typ, o.size, o.src = tar.TypeReg, e.size, e.ref
	default:
		return fmt.Errorf("%s: unsupported entry type", "/"+e.name)
	}
	if opts.Owner != nil {
		o.uid, o.gid = opts.Owner[0], opts.Owner[1]
	}
	if opts.Mode != 0 && o.typ == tar.TypeReg {
		o.mode = int64(opts.Mode.Perm())
	}
	out[dest] = o
	return nil
}

// spool copies the bytes of every selected regular file out of its layer into
// spoolDir, one sequential pass per layer that holds any of them.
func (v *View) spool(dir string, names []string, out map[string]*outEnt) error {
	type key struct{ layer, seq int }
	want := map[int]map[int][]*outEnt{}
	for _, n := range names {
		e := out[n]
		if e.typ != tar.TypeReg || e.size == 0 {
			continue
		}
		k := key{e.src.layer, e.src.seq}
		if want[k.layer] == nil {
			want[k.layer] = map[int][]*outEnt{}
		}
		want[k.layer][k.seq] = append(want[k.layer][k.seq], e)
	}
	layers := make([]int, 0, len(want))
	for l := range want {
		layers = append(layers, l)
	}
	sort.Ints(layers)
	buf := make([]byte, 128<<10)
	for _, li := range layers {
		if err := func() error {
			rc, err := openLayer(v.layers[li])
			if err != nil {
				return err
			}
			defer rc.Close()
			tr := tar.NewReader(rc)
			remaining := len(want[li])
			for seq := 0; remaining > 0; seq++ {
				h, err := tr.Next()
				if err == io.EOF {
					return fmt.Errorf("layer %d changed while reading", li)
				}
				if err != nil {
					return err
				}
				users := want[li][seq]
				if users == nil {
					continue
				}
				if h.Typeflag != tar.TypeReg || h.Size != users[0].size {
					return fmt.Errorf("layer %d changed while reading", li)
				}
				p := filepath.Join(dir, fmt.Sprintf("%d-%d", li, seq))
				f, err := os.Create(p)
				if err != nil {
					return err
				}
				n, err := io.CopyBuffer(f, struct{ io.Reader }{tr}, buf)
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					return err
				}
				if n != h.Size {
					return fmt.Errorf("layer %d: short read of %d-%d", li, li, seq)
				}
				for _, u := range users {
					u.spool = p
				}
				remaining--
			}
			return nil
		}(); err != nil {
			return err
		}
	}
	return nil
}

func writeFromLayer(names []string, ents map[string]*outEnt, mt time.Time, level int) (_ *fileLayer, err error) {
	f, err := os.CreateTemp("", "cf-layer-*.tar.gz")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	bw := bufio.NewWriterSize(f, 256<<10)
	digest := newCountHash()
	gz, err := gzip.NewWriterLevel(io.MultiWriter(bw, digest), level)
	if err != nil {
		return nil, err
	}
	diff := newCountHash()
	tw := tar.NewWriter(io.MultiWriter(gz, diff))
	buf := make([]byte, 128<<10)
	var st LayerStats
	for _, n := range names {
		e := ents[n]
		h := &tar.Header{Typeflag: e.typ, Name: e.name, Mode: e.mode, Uid: e.uid, Gid: e.gid, ModTime: mt, Format: tar.FormatGNU}
		switch e.typ {
		case tar.TypeDir:
			h.Name += "/"
		case tar.TypeSymlink, tar.TypeLink:
			h.Linkname = e.link
		case tar.TypeReg:
			h.Size = e.size
		}
		if err = tw.WriteHeader(h); err != nil {
			return nil, err
		}
		st.add(h.Typeflag, h.Size)
		if e.typ != tar.TypeReg || e.size == 0 {
			continue
		}
		sf, oerr := os.Open(e.spool)
		if oerr != nil {
			return nil, oerr
		}
		cn, cerr := io.CopyBuffer(tw, struct{ io.Reader }{sf}, buf)
		sf.Close()
		if cerr != nil {
			return nil, cerr
		}
		if cn != e.size {
			return nil, fmt.Errorf("%s: spooled %d of %d bytes", n, cn, e.size)
		}
	}
	if err = tw.Close(); err != nil {
		return nil, err
	}
	if err = gz.Close(); err != nil {
		return nil, err
	}
	if err = bw.Flush(); err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	dh, err := v1.NewHash("sha256:" + hexOf(digest))
	if err != nil {
		return nil, err
	}
	xh, err := v1.NewHash("sha256:" + hexOf(diff))
	if err != nil {
		return nil, err
	}
	return &fileLayer{path: f.Name(), digest: dh, diffID: xh, size: digest.n, stats: st}, nil
}

// ReleaseExcept deletes the temp layer files of every image in imgs that are
// not also layers of keep. Use it when a multi-stage build is done: keep is
// the output image (released later by the caller), imgs are all stage images.
func ReleaseExcept(keep v1.Image, imgs ...v1.Image) error {
	kept := map[string]bool{}
	if keep != nil {
		ls, err := keep.Layers()
		if err != nil {
			return err
		}
		for _, l := range ls {
			if fl, ok := l.(*fileLayer); ok {
				kept[fl.path] = true
			}
		}
	}
	var first error
	for _, img := range imgs {
		if img == nil {
			continue
		}
		ls, err := img.Layers()
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		for _, l := range ls {
			fl, ok := l.(*fileLayer)
			if !ok || kept[fl.path] {
				continue
			}
			if err := os.Remove(fl.path); err != nil && !os.IsNotExist(err) && first == nil {
				first = err
			}
		}
	}
	return first
}

// resolveFromDirs applies the D-021 rules with InspectBase to the entries of an
// AppendFrom layer over a non-empty base: the destination directory of a
// directory source is dropped when the base already has that directory (its
// metadata is left alone), implicit parent directories are added (root:root
// 0755) only when absent, and conflicts with base files or symlinks fail.
func resolveFromDirs(base v1.Image, out map[string]*outEnt, opts FromOptions) error {
	layers, err := base.Layers()
	if err != nil {
		return err
	}
	want := map[string]baseState{}
	for n := range out {
		want[n] = stAbsent
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			want[p] = stAbsent
		}
	}
	if err := scanBase(layers, want); err != nil {
		return err
	}
	for p := range opts.KnownDirs { // created by earlier steps of this stage
		if st, ok := want[p]; ok && st == stAbsent {
			want[p] = stDir
		}
	}
	for n := range want {
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			if want[p] == stOther {
				return fmt.Errorf("%q lies below %q which is a file or symlink in the base image", n, p)
			}
		}
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := out[n]
		switch st := want[n]; {
		case st == stAbsent:
		case e.typ != tar.TypeDir:
			if st == stDir {
				return fmt.Errorf("%q is a directory in the base image; Docker would copy into it, ctrsp does not support that yet", n)
			}
		case st == stOther:
			return fmt.Errorf("%q is a file or symlink in the base image but a directory here", n)
		case e.root:
			delete(out, n)
		}
	}
	parents := map[string]bool{}
	for n := range out {
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			parents[p] = true
		}
	}
	for p := range parents {
		if _, ok := out[p]; !ok && want[p] == stAbsent {
			out[p] = newParentDir(p, opts)
		}
	}
	return nil
}

// newParentDir is an implicit parent directory created by AppendFrom: the
// D-027 rule (0755, or --chmod M & 0777 & ^022 with the KD-011 floor) and the
// --chown owner.
func newParentDir(name string, opts FromOptions) *outEnt {
	e := &outEnt{name: name, typ: tar.TypeDir, mode: createdDirMode(FileSpec{DirMode: opts.Mode}, true)}
	if opts.Owner != nil {
		e.uid, e.gid = opts.Owner[0], opts.Owner[1]
	} else if opts.AboveOwner != nil {
		if d := strings.Trim(opts.AboveDest, "/"); name == d || strings.HasPrefix(d, name+"/") {
			e.uid, e.gid = opts.AboveOwner[0], opts.AboveOwner[1]
		}
	}
	return e
}
