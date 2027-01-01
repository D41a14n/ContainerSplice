package image

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// tarMode converts a Go file mode to the tar mode field: permission bits plus
// setuid (04000), setgid (02000) and sticky (01000).
// specialBits are cleared from build-context modes by default (D-023, KD-007);
// only an explicit --chmod / FileSpec.Mode can set them.
const specialBits = fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

func tarMode(m fs.FileMode) int64 {
	r := int64(m.Perm())
	if m&fs.ModeSetuid != 0 {
		r |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		r |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		r |= 0o1000
	}
	return r
}

// ParseChmod parses a COPY --chmod value: octal digits only, 0 to 7777
// (special bits allowed, 000 allowed). Symbolic modes such as u+x are rejected.
func ParseChmod(s string) (fs.FileMode, error) {
	if s == "" {
		return 0, fmt.Errorf("empty mode")
	}
	var n uint32
	for _, c := range s {
		if c < '0' || c > '7' {
			return 0, fmt.Errorf("%q: only octal modes (0-7777) are supported, symbolic modes like u+x are not", s)
		}
		n = n<<3 | uint32(c-'0')
		if n > 0o7777 {
			return 0, fmt.Errorf("%q: mode out of range (max 7777)", s)
		}
	}
	m := fs.FileMode(n & 0o777)
	if n&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if n&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if n&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m, nil
}

type baseState int

const (
	stAbsent baseState = iota
	stDir
	stOther // file, symlink, device, ...
)

// resolveDirs applies the D-021 directory rules to entries (see AppendFiles).
func resolveDirs(base v1.Image, entries map[string]*entry, opts AppendOptions) error {
	layers, err := base.Layers()
	if err != nil {
		return err
	}
	hasBase := len(layers) > 0 && !opts.Link // --link: directories as over an empty base
	// candidate implicit parents, created with the attributes of the spec of the
	// sorted-first entry below them (D-027: mode rule, --chown owner)
	parents := map[string]*entry{}
	{
		sorted := make([]string, 0, len(entries))
		for n := range entries {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for _, n := range sorted {
			e := entries[n]
			for p := path.Dir(n); p != "."; p = path.Dir(p) {
				if _, ok := entries[p]; ok || parents[p] != nil {
					continue
				}
				pm := e.pmode
				if pm == 0 {
					pm = 0o755
				}
				parents[p] = &entry{name: p, typ: tar.TypeDir, mode: pm, uid: e.puid, gid: e.pgid}
			}
		}
	}
	if !hasBase {
		for p := range parents {
			entries[p] = parents[p]
		}
		return nil
	}
	if !opts.InspectBase && (opts.AutoInspect || opts.NoteOnly) {
		need := false
		for p, pe := range parents {
			if !opts.KnownDirs[p] && (pe.mode != 0o755 || pe.uid != 0 || pe.gid != 0) {
				need = true
			}
		}
		for _, e := range entries {
			if e.root && e.explicit && !opts.KnownDirs[e.name] && (e.mode != 0o755 || e.uid != 0 || e.gid != 0) {
				need = true
			}
		}
		if need {
			if opts.OnAutoInspect != nil {
				opts.OnAutoInspect()
			}
			if opts.AutoInspect {
				opts.InspectBase = true
			}
		}
	}
	if !opts.InspectBase {
		for _, e := range entries {
			if e.mkdir && !e.replace {
				return fmt.Errorf("creating directory %q needs InspectBase: the base is not empty and an existing directory must not be overwritten", e.name)
			}
		}
		for n, e := range entries {
			if e.root && !e.explicit {
				delete(entries, n)
			}
		}
		return nil
	}
	// InspectBase: ask about every entry path, implicit parent and ancestor.
	want := map[string]baseState{}
	for n := range entries {
		want[n] = stAbsent
		for p := path.Dir(n); p != "."; p = path.Dir(p) {
			want[p] = stAbsent
		}
	}
	if err := scanBase(layers, want); err != nil {
		return fmt.Errorf("inspect base: %w", err)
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
	var names []string
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := entries[n]
		switch st := want[n]; {
		case st == stAbsent:
		case e.typ != tar.TypeDir:
			if st == stDir {
				return fmt.Errorf("%q is a directory in the base image; Docker would copy into it, ctrsp does not support that yet", n)
			}
		case st == stOther:
			return fmt.Errorf("%q is a file or symlink in the base image but a directory here", n)
		case e.replace:
			// COPY --parents: the context directory replaces the base one, like Docker
		case e.root || e.mkdir:
			delete(entries, n) // existing base dir: leave its metadata alone
		}
	}
	for p, pe := range parents {
		if want[p] == stAbsent {
			entries[p] = pe
		}
	}
	return nil
}

// scanBase fills want with the state of each path in the merged base, reading
// layers top-down and stopping once everything is decided. Whiteouts
// (.wh.name) and opaque directories (.wh..wh..opq) hide lower layers.
//
// COST (D-025). Layers built by this process (temp files) are read first and
// are cheap. The remaining "original" layers (a local OCI layout or, worst
// case, a registry download) are read top-down only until every wanted path is
// decided; a path that exists nowhere is decided only after ALL original
// layers were read, so the worst case is one full pass over the base per
// distinct set of wanted paths. Answers for original layers are memoised for
// the life of the process (keyed by the layers' diffIDs), so later COPY or
// WORKDIR steps of the same build ask the registry for nothing they asked
// before. The result does not depend on timing or map order.
func scanBase(layers []v1.Layer, want map[string]baseState) error {
	open := make(map[string]bool, len(want))
	for p := range want {
		open[p] = true
	}
	nOrig := len(layers)
	for nOrig > 0 {
		if _, ok := layers[nOrig-1].(*fileLayer); !ok {
			break
		}
		nOrig--
	}
	if err := scanLayers(layers[nOrig:], want, open); err != nil {
		return err
	}
	if len(open) == 0 || nOrig == 0 {
		return nil
	}
	orig := layers[:nOrig]
	var kb strings.Builder
	for _, l := range orig {
		d, err := l.DiffID()
		if err != nil {
			return err
		}
		kb.WriteString(d.String())
		kb.WriteByte(',')
	}
	key := kb.String()
	scanMemo.Lock()
	known := scanMemo.m[key]
	for p := range open {
		if st, ok := known[p]; ok {
			want[p] = st
			delete(open, p)
		}
	}
	scanMemo.Unlock()
	if len(open) == 0 {
		return nil
	}
	todo := make([]string, 0, len(open))
	for p := range open {
		todo = append(todo, p)
	}
	if err := scanLayers(orig, want, open); err != nil {
		return err
	}
	scanMemo.Lock()
	if scanMemo.m[key] == nil {
		scanMemo.m[key] = map[string]baseState{}
	}
	for _, p := range todo { // everything asked is decided now (absent if never found)
		scanMemo.m[key][p] = want[p]
	}
	scanMemo.Unlock()
	return nil
}

var scanMemo = struct {
	sync.Mutex
	m map[string]map[string]baseState
}{m: map[string]map[string]baseState{}}

// scanLayers reads layers top-down; open holds the still undecided paths.
//
// A registry layer whose listing is in the persistent layer index (D-052) is
// not opened at all. A registry layer that is not indexed yet is read to its
// end, even when every path is decided earlier, so that its listing can be
// stored: the next build then needs no download for it. Both ways give the
// same answers as reading the tar stream.
func scanLayers(layers []v1.Layer, want map[string]baseState, open map[string]bool) error {
	for i := len(layers) - 1; i >= 0 && len(open) > 0; i-- {
		key := layerIndexKey(layers[i])
		var opaque, whiteouts []string
		if ix := lookupIndexFor(key); ix != nil {
			for p := range open {
				if st, ok := ix.ents[p]; ok {
					want[p] = st
					delete(open, p)
				}
			}
			opaque, whiteouts = ix.opaque, ix.whiteouts
		} else {
			var err error
			if opaque, whiteouts, err = readLayerListing(layers[i], key, want, open); err != nil {
				return err
			}
		}
		// Whiteouts and opaque directories hide LOWER layers only. They are applied
		// after the whole layer was read, so entries of this layer that were
		// recreated after (or before) their whiteout stay visible, whatever the
		// order of the tar entries.
		for _, t := range whiteouts {
			for p := range open {
				if p == t || strings.HasPrefix(p, t+"/") {
					delete(open, p) // stays absent
				}
			}
		}
		for _, o := range opaque {
			for p := range open {
				if o == "" || strings.HasPrefix(p, o+"/") {
					delete(open, p)
				}
			}
		}
	}
	return nil
}

func lookupIndexFor(key string) *layerIndex {
	if key == "" {
		return nil
	}
	return lookupLayerIndex(key)
}

// readLayerListing reads the tar stream of one layer, decides the open paths it
// holds and returns its opaque directories and whiteout targets. With an index
// key it also collects the layer's listing and stores it once the stream ended
// without error.
func readLayerListing(l v1.Layer, key string, want map[string]baseState, open map[string]bool) (opaque, whiteouts []string, err error) {
	rc, err := openLayer(l)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	var b *indexBuilder
	if key != "" {
		b = newIndexBuilder()
		layerIndexReads.Add(1)
	}
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		n := strings.Trim(path.Clean("/"+h.Name), "/")
		dir, base := path.Dir(n), path.Base(n)
		if dir == "." {
			dir = ""
		}
		switch {
		case base == ".wh..wh..opq":
			opaque = append(opaque, dir)
			b.opaqueDir(dir)
		case strings.HasPrefix(base, ".wh."):
			whiteouts = append(whiteouts, path.Join(dir, base[4:]))
			b.whiteout(path.Join(dir, base[4:]))
		default:
			if open[n] {
				if h.Typeflag == tar.TypeDir {
					want[n] = stDir
				} else {
					want[n] = stOther
				}
				delete(open, n)
			}
			b.entry(n, h.Typeflag == tar.TypeDir)
		}
		if len(open) == 0 && !b.active() {
			return opaque, whiteouts, nil // everything decided: do not read the rest of the layer
		}
	}
	if b.active() {
		// The tar reader stops at the end-of-archive marker. Read the stream to its
		// real end so that a truncated or altered download is noticed (the digest
		// check of a registry layer reports at EOF) before the listing is kept.
		if _, err := io.Copy(io.Discard, rc); err != nil {
			return nil, nil, err
		}
		storeLayerIndex(key, b.ix)
	}
	return opaque, whiteouts, nil
}

// layerMediaType picks the layer media type matching the base manifest.
func layerMediaType(base v1.Image) types.MediaType {
	if mt, err := base.MediaType(); err == nil && mt == types.OCIManifestSchema1 {
		return types.OCILayer
	}
	return types.DockerLayer
}

// ToOCI returns img with OCI media types for the manifest, config and layers.
// Blobs are unchanged; the manifest digest is a pure function of the inputs.
// An image that is already OCI is returned as is.
func ToOCI(img v1.Image) (v1.Image, error) {
	mt, err := img.MediaType()
	if err != nil {
		return nil, err
	}
	m, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	ok := mt == types.OCIManifestSchema1 && m.Config.MediaType == types.OCIConfigJSON
	for _, l := range m.Layers {
		ok = ok && ociLayerType(l.MediaType) == l.MediaType
	}
	if ok {
		return img, nil
	}
	return &ociImage{Image: img}, nil
}

func ociLayerType(t types.MediaType) types.MediaType {
	switch t {
	case types.DockerLayer:
		return types.OCILayer
	case types.DockerUncompressedLayer:
		return types.OCIUncompressedLayer
	case types.DockerForeignLayer:
		return types.OCIRestrictedLayer
	}
	return t
}

type ociImage struct{ v1.Image }

func (o *ociImage) MediaType() (types.MediaType, error) { return types.OCIManifestSchema1, nil }

func (o *ociImage) Manifest() (*v1.Manifest, error) {
	m, err := o.Image.Manifest()
	if err != nil {
		return nil, err
	}
	m = m.DeepCopy()
	m.MediaType = types.OCIManifestSchema1
	m.Config.MediaType = types.OCIConfigJSON
	for i := range m.Layers {
		m.Layers[i].MediaType = ociLayerType(m.Layers[i].MediaType)
	}
	return m, nil
}

func (o *ociImage) RawManifest() ([]byte, error) {
	m, err := o.Manifest()
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

func (o *ociImage) Digest() (v1.Hash, error) { return partial.Digest(o) }
func (o *ociImage) Size() (int64, error)     { return partial.Size(o) }

func (o *ociImage) Layers() ([]v1.Layer, error) {
	ls, err := o.Image.Layers()
	if err != nil {
		return nil, err
	}
	out := make([]v1.Layer, len(ls))
	for i, l := range ls {
		out[i] = toOCILayer(l)
	}
	return out, nil
}

// toOCILayer gives a layer the OCI media type. A registry layer stays
// mountable, so a push still mounts it from its repository instead of uploading
// it. LayerByDigest and LayerByDiffID need this too: mutate.Annotations on top
// of an ociImage reads the layers through them.
func toOCILayer(l v1.Layer) v1.Layer {
	if ml, ok := l.(*remote.MountableLayer); ok {
		return &remote.MountableLayer{Layer: ociLayer{ml.Layer}, Reference: ml.Reference}
	}
	return ociLayer{l}
}

func (o *ociImage) LayerByDigest(h v1.Hash) (v1.Layer, error) {
	l, err := o.Image.LayerByDigest(h)
	if err != nil {
		return nil, err
	}
	return toOCILayer(l), nil
}

func (o *ociImage) LayerByDiffID(h v1.Hash) (v1.Layer, error) {
	l, err := o.Image.LayerByDiffID(h)
	if err != nil {
		return nil, err
	}
	return toOCILayer(l), nil
}

type ociLayer struct{ v1.Layer }

func (l ociLayer) MediaType() (types.MediaType, error) {
	t, err := l.Layer.MediaType()
	return ociLayerType(t), err
}

// ResetScanMemo forgets the remembered answers of base inspections (tests).
func ResetScanMemo() {
	scanMemo.Lock()
	scanMemo.m = map[string]map[string]baseState{}
	scanMemo.Unlock()
	ResetLayerIndex()
}

// ForgetScans drops what this process remembers of base inspections (the
// answers and the layer listings held in memory) but keeps the index files:
// the state a new process starts with (tests).
func ForgetScans() {
	scanMemo.Lock()
	scanMemo.m = map[string]map[string]baseState{}
	scanMemo.Unlock()
	layerIdx.Lock()
	layerIdx.mem = map[string]*layerIndex{}
	layerIdx.Unlock()
	layerIndexHits.Store(0)
	layerIndexReads.Store(0)
}
