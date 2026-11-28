package image

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Persistent base-layer index (D-052).
//
// Inspecting a base (scanBase) only needs to know, per layer, which paths the
// layer holds, whether each is a directory, and which whiteouts and opaque
// directories it carries. Reading that from a registry layer means downloading
// and unpacking the whole layer. The index keeps exactly this listing on disk,
// one small file per layer, so that only the first build on a machine
// downloads a base layer for inspection; later builds read the listing.
//
// The key is the layer's COMPRESSED digest, the one in the image manifest: it
// names the exact blob the build would otherwise download, so an index entry
// can never be stale. The listing holds no file contents, modes, owners or
// times. An index is written only after the layer was read to its end without
// error (for a registry layer that includes the digest verification of the
// download). A missing, damaged or unreadable index file is ignored and the
// layer is read as before; a failure to write one never fails the build. The
// build output is the same with and without the index.
const (
	layerIndexMagic = "ctrsp-layer-index 1"
	// maxLayerIndexBytes bounds the path bytes of one layer's listing (memory
	// while building it). A layer above it is not indexed and is read normally.
	maxLayerIndexBytes = 64 << 20
)

// layerIndex is the listing of one layer as scanLayers needs it.
type layerIndex struct {
	ents      map[string]baseState // first tar entry of each path: stDir or stOther
	whiteouts []string             // paths hidden in lower layers (.wh.<name>)
	opaque    []string             // directories whose lower content is hidden ("" is the root)
}

var layerIdx = struct {
	sync.Mutex
	dir string                 // "" = index off
	mem map[string]*layerIndex // loaded or built in this process
}{mem: map[string]*layerIndex{}}

// Counters for tests and notes: listings served from the index, and layers
// that had to be read (and were indexed when possible).
var layerIndexHits, layerIndexReads atomic.Int64

// SetLayerIndexDir turns the persistent base-layer index on (dir is the cache
// directory; the files live below dir/layer-index/v1) or off (dir == "").
func SetLayerIndexDir(dir string) {
	layerIdx.Lock()
	defer layerIdx.Unlock()
	if dir != layerIdx.dir {
		layerIdx.mem = map[string]*layerIndex{}
	}
	layerIdx.dir = dir
}

// LayerIndexStats reports how many layer listings were served from the index
// and how many layers were read since the last ResetLayerIndex.
func LayerIndexStats() (hits, reads int64) {
	return layerIndexHits.Load(), layerIndexReads.Load()
}

// ResetLayerIndex forgets the listings held in memory, resets the counters and
// deletes the index files of the current index directory (tests).
func ResetLayerIndex() {
	layerIdx.Lock()
	defer layerIdx.Unlock()
	layerIdx.mem = map[string]*layerIndex{}
	layerIndexHits.Store(0)
	layerIndexReads.Store(0)
	if layerIdx.dir != "" {
		os.RemoveAll(filepath.Join(layerIdx.dir, "layer-index"))
	}
}

// layerIndexKey returns the index key of a layer, or "" when the layer is not
// indexed: the index is off, or the layer does not come from a registry (local
// layers are cheap to read and need no index).
func layerIndexKey(l v1.Layer) string {
	if _, ok := l.(*remote.MountableLayer); !ok {
		return ""
	}
	layerIdx.Lock()
	on := layerIdx.dir != ""
	layerIdx.Unlock()
	if !on {
		return ""
	}
	d, err := l.Digest() // from the manifest: no download
	if err != nil || d.Algorithm != "sha256" || len(d.Hex) != 64 || strings.Trim(d.Hex, "0123456789abcdef") != "" {
		return ""
	}
	return d.String()
}

func layerIndexPath(dir, key string) string {
	return filepath.Join(dir, "layer-index", "v1", "sha256", strings.TrimPrefix(key, "sha256:"))
}

// lookupLayerIndex returns the listing of the layer from memory or disk, or nil.
func lookupLayerIndex(key string) *layerIndex {
	layerIdx.Lock()
	defer layerIdx.Unlock()
	if ix := layerIdx.mem[key]; ix != nil {
		layerIndexHits.Add(1)
		return ix
	}
	if layerIdx.dir == "" {
		return nil
	}
	b, err := os.ReadFile(layerIndexPath(layerIdx.dir, key))
	if err != nil {
		return nil
	}
	ix, err := decodeLayerIndex(b, key)
	if err != nil {
		return nil // damaged or foreign file: read the layer and write a new one
	}
	layerIdx.mem[key] = ix
	layerIndexHits.Add(1)
	return ix
}

// storeLayerIndex keeps a complete listing in memory and writes it to disk.
// Write errors are ignored: the index is an optimisation.
func storeLayerIndex(key string, ix *layerIndex) {
	layerIdx.Lock()
	defer layerIdx.Unlock()
	layerIdx.mem[key] = ix
	if layerIdx.dir == "" {
		return
	}
	p := layerIndexPath(layerIdx.dir, key)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return
	}
	_, werr := f.Write(encodeLayerIndex(ix, key))
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Rename(f.Name(), p) != nil {
		os.Remove(f.Name())
	}
}

// File format: gzip (its CRC detects truncation and damage) of
//
//	ctrsp-layer-index 1\n
//	<layer digest>\n
//	then one record per item: a type byte, the path, a NUL byte
//	  d = directory, o = anything else, w = whiteout target, q = opaque directory
//
// Paths are stored exactly as scanLayers compares them (cleaned, no leading or
// trailing slash; bytes, not necessarily UTF-8). Records are sorted, so the
// same layer always gives the same file.
func encodeLayerIndex(ix *layerIndex, key string) []byte {
	recs := make([]string, 0, len(ix.ents)+len(ix.whiteouts)+len(ix.opaque))
	for n, st := range ix.ents {
		if st == stDir {
			recs = append(recs, "d"+n)
		} else {
			recs = append(recs, "o"+n)
		}
	}
	for _, n := range ix.whiteouts {
		recs = append(recs, "w"+n)
	}
	for _, n := range ix.opaque {
		recs = append(recs, "q"+n)
	}
	sort.Strings(recs)
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	w := bufio.NewWriter(zw)
	fmt.Fprintf(w, "%s\n%s\n", layerIndexMagic, key)
	for _, r := range recs {
		w.WriteString(r)
		w.WriteByte(0)
	}
	w.Flush()
	zw.Close()
	return buf.Bytes()
}

func decodeLayerIndex(b []byte, key string) (*layerIndex, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	const limit = maxLayerIndexBytes + 1<<20            // listing plus header
	raw, err := io.ReadAll(io.LimitReader(zr, limit+1)) // verifies the CRC at the end
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("layer index: larger than any index ctrsp writes")
	}
	head := layerIndexMagic + "\n" + key + "\n"
	if !bytes.HasPrefix(raw, []byte(head)) {
		return nil, fmt.Errorf("layer index: wrong header")
	}
	raw = raw[len(head):]
	ix := &layerIndex{ents: map[string]baseState{}}
	for len(raw) > 0 {
		i := bytes.IndexByte(raw, 0)
		if i < 1 {
			return nil, fmt.Errorf("layer index: broken record")
		}
		n := string(raw[1:i])
		switch raw[0] {
		case 'd':
			ix.ents[n] = stDir
		case 'o':
			ix.ents[n] = stOther
		case 'w':
			ix.whiteouts = append(ix.whiteouts, n)
		case 'q':
			ix.opaque = append(ix.opaque, n)
		default:
			return nil, fmt.Errorf("layer index: unknown record type %q", raw[0])
		}
		raw = raw[i+1:]
	}
	return ix, nil
}

// indexBuilder collects the listing of a layer while scanLayers reads it.
type indexBuilder struct {
	ix    *layerIndex
	bytes int
	over  bool // the layer is too large to index
}

func newIndexBuilder() *indexBuilder {
	return &indexBuilder{ix: &layerIndex{ents: map[string]baseState{}}}
}

func (b *indexBuilder) grow(n string) bool {
	if b == nil || b.over {
		return false
	}
	if b.bytes += len(n) + 2; b.bytes > maxLayerIndexBytes || strings.IndexByte(n, 0) >= 0 { // NUL is the record separator
		b.over, b.ix = true, nil
		return false
	}
	return true
}

func (b *indexBuilder) entry(n string, dir bool) {
	if !b.grow(n) {
		return
	}
	if _, seen := b.ix.ents[n]; seen {
		return // scanLayers decides by the first entry of a path
	}
	if dir {
		b.ix.ents[n] = stDir
	} else {
		b.ix.ents[n] = stOther
	}
}

func (b *indexBuilder) whiteout(n string) {
	if b.grow(n) {
		b.ix.whiteouts = append(b.ix.whiteouts, n)
	}
}

func (b *indexBuilder) opaqueDir(n string) {
	if b.grow(n) {
		b.ix.opaque = append(b.ix.opaque, n)
	}
}

// active reports whether the builder still collects (the caller must then read
// the layer to its end instead of stopping early).
func (b *indexBuilder) active() bool { return b != nil && !b.over }
