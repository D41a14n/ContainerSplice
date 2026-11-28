package image

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Limits of the per-build layer cache (D-034).
const (
	// MaxCachedLayerBytes bounds the COMPRESSED size of a cached registry layer.
	MaxCachedLayerBytes = 256 << 20
	// DefaultMaxLayerBytes bounds the UNCOMPRESSED bytes stored for one layer
	// (env CTRSP_FETCH_CACHE_MAX_LAYER_BYTES overrides it).
	DefaultMaxLayerBytes = 2 << 30
	// DefaultMaxTotalBytes bounds the uncompressed bytes stored for all layers of
	// a build (env CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES overrides it).
	DefaultMaxTotalBytes = 8 << 30
	// maxRestarts is how often a broken registry stream of one layer is
	// restarted before the build fails.
	maxRestarts = 2
)

func envBytes(name string, def int64) int64 {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// openLayer returns the uncompressed tar stream of a layer. A layer that comes
// from a registry (*remote.MountableLayer) is fetched at most once per build in
// the normal case: the first reader pulls the stream into a temp file on demand
// and every later reader (index pass, content pass, inspection of another
// stage) is served from that file. A reader that stops early does not make the
// rest be downloaded; a later reader continues the same download. The stored
// bytes are verified against the layer's DiffID before the layer counts as
// complete. Layers above the size caps, layers whose caching fails (disk full),
// and layers that are not registry layers are streamed directly, with identical
// bytes. The cache is dropped by Release / ReleaseFetchCache.
func openLayer(l v1.Layer) (io.ReadCloser, error) {
	if _, ok := l.(*remote.MountableLayer); !ok {
		return l.Uncompressed()
	}
	size, err := l.Size()
	if err != nil || size > MaxCachedLayerBytes {
		return l.Uncompressed()
	}
	d, err := l.Digest()
	if err != nil {
		return nil, err
	}
	fetchCache.Lock()
	e := fetchCache.m[d.String()]
	if e == nil {
		f, err := os.CreateTemp("", "cf-fetch-*")
		if err != nil {
			fetchCache.Unlock()
			return l.Uncompressed()
		}
		e = &fetchEntry{layer: l, digest: d.String(), f: f, h: sha256.New(),
			maxLayer: envBytes("CTRSP_FETCH_CACHE_MAX_LAYER_BYTES", DefaultMaxLayerBytes)}
		fetchCache.m[d.String()] = e
	}
	fetchCache.Unlock()
	return &entryReader{e: e}, nil
}

// The cache key is the compressed digest, shared by every repository of this
// process; the cache is meant for the single build of a 'ctrsp build' run (not
// for concurrent builds in one process).
var fetchCache = struct {
	sync.Mutex
	m map[string]*fetchEntry
}{m: map[string]*fetchEntry{}}

var fetchTotal atomic.Int64 // stored bytes of all entries

// fetchWriteAt is a hook for tests (a failing disk).
var fetchWriteAt = func(f *os.File, b []byte, off int64) error { _, err := f.WriteAt(b, off); return err }

// ReleaseFetchCache deletes the temp files of the per-build layer cache. Release
// calls it; 'ctrsp build' also defers it, so a failed build cleans up too.
func ReleaseFetchCache() {
	fetchCache.Lock()
	defer fetchCache.Unlock()
	for k, e := range fetchCache.m {
		e.close()
		delete(fetchCache.m, k)
	}
	fetchTotal.Store(0)
}

// FetchCacheSize reports how many layers are cached (for tests).
func FetchCacheSize() int {
	fetchCache.Lock()
	defer fetchCache.Unlock()
	return len(fetchCache.m)
}

type fetchEntry struct {
	mu       sync.Mutex
	layer    v1.Layer
	digest   string
	src      io.ReadCloser // the single registry stream, opened on the first pull
	f        *os.File
	h        hash.Hash // over the bytes stored so far
	n        int64     // bytes of the uncompressed layer already in f
	done     bool      // complete AND verified
	bypass   bool      // not cached (cap exceeded or disk error): readers stream directly
	restarts int
	maxLayer int64
	err      error
}

// dropFile removes the temp file and its accounting. e.mu is held.
func (e *fetchEntry) dropFile() {
	if e.src != nil {
		e.src.Close()
		e.src = nil
	}
	if e.f != nil {
		name := e.f.Name()
		e.f.Close()
		os.Remove(name)
		e.f = nil
	}
	fetchTotal.Add(-e.n)
	e.n = 0
}

func (e *fetchEntry) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dropFile()
	if !e.bypass {
		e.err = fmt.Errorf("layer cache released")
	}
}

func restartable(err error) bool {
	var ne net.Error
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne) || strings.Contains(err.Error(), "connection reset")
}

// goBypass gives up caching this layer: the stored file is deleted and every
// reader streams the layer directly (own stream, same bytes). e.mu is held.
func (e *fetchEntry) goBypass() {
	e.dropFile()
	e.bypass = true
}

// pull appends the next chunk of the layer to the file. e.mu is held.
func (e *fetchEntry) pull() {
	if e.f == nil {
		e.err = fmt.Errorf("layer cache released")
		return
	}
	if e.src == nil {
		src, err := e.layer.Uncompressed()
		if err != nil {
			e.err = err
			return
		}
		e.src = src
	}
	buf := make([]byte, 256<<10)
	n, err := e.src.Read(buf)
	if n > 0 {
		if e.n+int64(n) > e.maxLayer || fetchTotal.Load()+int64(n) > envBytes("CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES", DefaultMaxTotalBytes) {
			e.goBypass()
			return
		}
		if werr := fetchWriteAt(e.f, buf[:n], e.n); werr != nil {
			e.goBypass() // e.g. disk full: never serve a partial file; stream directly instead
			return
		}
		e.h.Write(buf[:n])
		e.n += int64(n)
		fetchTotal.Add(int64(n))
	}
	switch {
	case err == io.EOF:
		e.src.Close()
		e.src = nil
		want, derr := e.layer.DiffID()
		if derr != nil {
			e.err = fmt.Errorf("layer %s: cannot verify the stored bytes: %w", e.digest, derr)
			e.dropFile()
			return
		}
		if got := fmt.Sprintf("sha256:%x", e.h.Sum(nil)); got != want.String() {
			e.err = fmt.Errorf("layer %s: stored bytes have diffID %s, want %s", e.digest, got, want)
			e.dropFile()
			return
		}
		e.done = true
	case err != nil && restartable(err) && e.restarts < maxRestarts:
		// the stream broke (for example an idle connection of an early-exit reader):
		// start the download again and skip what is already stored. The skipped
		// prefix is not trusted blindly: the DiffID check at the end covers all bytes.
		e.restarts++
		e.src.Close()
		e.src = nil
		src, oerr := e.layer.Uncompressed()
		if oerr != nil {
			e.err = oerr
			return
		}
		if _, cerr := io.CopyN(io.Discard, src, e.n); cerr != nil {
			src.Close()
			e.err = fmt.Errorf("layer %s: restart %d failed at byte %d: %w", e.digest, e.restarts, e.n, cerr)
			return
		}
		e.src = src
	case err != nil:
		e.err = fmt.Errorf("layer %s: stream failed at byte %d after %d restarts: %w", e.digest, e.n, e.restarts, err)
	}
}

type entryReader struct {
	e      *fetchEntry
	pos    int64
	direct io.ReadCloser // after the entry went to bypass
}

func (r *entryReader) Read(p []byte) (int, error) {
	if r.direct != nil {
		return r.direct.Read(p)
	}
	e := r.e
	e.mu.Lock()
	for r.pos >= e.n && !e.done && !e.bypass && e.err == nil {
		e.pull()
	}
	if e.bypass {
		layer := e.layer
		e.mu.Unlock()
		rc, err := layer.Uncompressed() // own stream; skip what this reader already consumed
		if err != nil {
			return 0, err
		}
		if _, err := io.CopyN(io.Discard, rc, r.pos); err != nil {
			rc.Close()
			return 0, err
		}
		r.direct = rc
		return r.direct.Read(p)
	}
	defer e.mu.Unlock()
	if r.pos < e.n {
		want := int64(len(p))
		if rest := e.n - r.pos; rest < want {
			want = rest
		}
		n, err := e.f.ReadAt(p[:want], r.pos)
		r.pos += int64(n)
		if err == io.EOF {
			err = nil
		}
		return n, err
	}
	if e.err != nil {
		return 0, e.err
	}
	return 0, io.EOF
}

func (r *entryReader) Close() error { // the entry outlives its readers
	if r.direct != nil {
		return r.direct.Close()
	}
	return nil
}
