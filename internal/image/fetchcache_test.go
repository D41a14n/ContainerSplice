package image

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

type fakeRemoteLayer struct {
	v1.Layer
	opens int
	size  int64
	// breakAfter, if > 0, makes the FIRST stream fail after that many bytes
	breakAfter int
	// breakAlways makes EVERY stream fail after breakAfter bytes
	breakAlways bool
	diffID      *v1.Hash // overrides DiffID() (a corrupt layer)
}

func (f *fakeRemoteLayer) DiffID() (v1.Hash, error) {
	if f.diffID != nil {
		return *f.diffID, nil
	}
	return f.Layer.DiffID()
}

func (f *fakeRemoteLayer) Size() (int64, error) {
	if f.size != 0 {
		return f.size, nil
	}
	return f.Layer.Size()
}

type breakingReader struct {
	io.ReadCloser
	left int
}

func (b *breakingReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if len(p) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= n
	return n, err
}

func (f *fakeRemoteLayer) Uncompressed() (io.ReadCloser, error) {
	f.opens++
	rc, err := f.Layer.Uncompressed()
	if err == nil && (f.opens == 1 || f.breakAlways) && f.breakAfter > 0 {
		return &breakingReader{rc, f.breakAfter}, nil
	}
	return rc, err
}

func remoteLike(t *testing.T, f *fakeRemoteLayer) v1.Layer {
	t.Helper()
	ref, _ := name.ParseReference("example.invalid/base:v1")
	return &remote.MountableLayer{Layer: f, Reference: ref}
}

func fakeLayer(t *testing.T) (*fakeRemoteLayer, []byte) {
	t.Helper()
	var files []bf
	for i := 0; i < 400; i++ {
		files = append(files, bf{name: "dir/f" + string(rune('a'+i%26)) + string(rune('a'+i/26)), mode: 0o644})
	}
	l := layerOf(t, "application/vnd.docker.image.rootfs.diff.tar.gzip", files)
	rc, err := l.Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := io.ReadAll(rc)
	return &fakeRemoteLayer{Layer: l}, want
}

// D-034: one stream per layer; an early-exit reader does not force the rest of
// the download; later readers continue the same stream; the temp files go away.
func TestFetchCacheOneStreamPerLayer(t *testing.T) {
	defer ReleaseFetchCache()
	f, want := fakeLayer(t)
	l := remoteLike(t, f)
	r1, err := openLayer(l)
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 700)
	if _, err := io.ReadFull(r1, head); err != nil { // an inspection that stops early
		t.Fatal(err)
	}
	r1.Close()
	if !bytes.Equal(head, want[:700]) {
		t.Fatal("first bytes differ")
	}
	r2, _ := openLayer(l)
	got, err := io.ReadAll(r2)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("full read differs: %v (%d vs %d bytes)", err, len(got), len(want))
	}
	r3, _ := openLayer(l)
	got, _ = io.ReadAll(r3)
	if !bytes.Equal(got, want) {
		t.Fatal("third read differs")
	}
	if f.opens != 1 {
		t.Errorf("layer opened %d times, want 1", f.opens)
	}
	var tmp string
	fetchCache.Lock()
	for _, e := range fetchCache.m {
		tmp = e.f.Name()
	}
	fetchCache.Unlock()
	if tmp == "" || FetchCacheSize() != 1 {
		t.Fatalf("expected one cached layer, got %d", FetchCacheSize())
	}
	ReleaseFetchCache()
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("temp file %s must be removed by ReleaseFetchCache (err=%v)", tmp, err)
	}
}

// A stream that breaks while idle is restarted once and skipped forward; the
// bytes the reader sees are still exact.
func TestFetchCacheResumesAfterBrokenStream(t *testing.T) {
	defer ReleaseFetchCache()
	f, want := fakeLayer(t)
	f.breakAfter = 900
	l := remoteLike(t, f)
	r, _ := openLayer(l)
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read after a broken stream: %v (%d vs %d bytes)", err, len(got), len(want))
	}
	if f.opens != 2 {
		t.Errorf("opens = %d, want 2 (one restart)", f.opens)
	}
}

// Layers above the size bound and layers that are not registry layers are read
// directly, as before.
func TestFetchCacheBypass(t *testing.T) {
	defer ReleaseFetchCache()
	f, _ := fakeLayer(t)
	f.size = MaxCachedLayerBytes + 1
	l := remoteLike(t, f)
	for i := 0; i < 2; i++ {
		r, _ := openLayer(l)
		io.Copy(io.Discard, r)
	}
	if f.opens != 2 || FetchCacheSize() != 0 {
		t.Errorf("big layer: opens=%d cached=%d, want 2 and 0", f.opens, FetchCacheSize())
	}
	plain, _ := fakeLayer(t)
	for i := 0; i < 2; i++ {
		r, _ := openLayer(plain) // not a *remote.MountableLayer
		io.Copy(io.Discard, r)
	}
	if plain.opens != 2 || FetchCacheSize() != 0 {
		t.Errorf("non-registry layer: opens=%d cached=%d", plain.opens, FetchCacheSize())
	}
}

// A registry that keeps cutting the body: bounded restarts, then a clean error
// naming the layer digest and the byte offset (no endless re-download).
func TestFetchCacheTruncatingRegistryFailsCleanly(t *testing.T) {
	defer ReleaseFetchCache()
	f, _ := fakeLayer(t)
	f.breakAfter, f.breakAlways = 900, true
	l := remoteLike(t, f)
	r, _ := openLayer(l)
	_, err := io.ReadAll(r)
	d, _ := l.Digest()
	if err == nil || !strings.Contains(err.Error(), d.String()) || !strings.Contains(err.Error(), "stream failed at byte") {
		t.Fatalf("want a clear error naming the layer and the offset, got %v", err)
	}
	if f.opens != 1+maxRestarts {
		t.Errorf("opens = %d, want %d (first stream + %d restarts)", f.opens, 1+maxRestarts, maxRestarts)
	}
	// a second reader gets the same error without opening the layer again
	r2, _ := openLayer(l)
	if _, err2 := io.ReadAll(r2); err2 == nil || f.opens != 1+maxRestarts {
		t.Errorf("second reader: err=%v opens=%d", err2, f.opens)
	}
}

// A mismatch with the DiffID is never restarted and never served as complete.
func TestFetchCacheVerifiesDiffID(t *testing.T) {
	defer ReleaseFetchCache()
	f, _ := fakeLayer(t)
	bad := v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("0", 64)}
	f.diffID = &bad
	l := remoteLike(t, f)
	r, _ := openLayer(l)
	_, err := io.ReadAll(r)
	if err == nil || !strings.Contains(err.Error(), "diffID") {
		t.Fatalf("want a diffID mismatch error, got %v", err)
	}
	if f.opens != 1 {
		t.Errorf("a verification error must not restart the download (opens=%d)", f.opens)
	}
	fetchCache.Lock()
	for _, e := range fetchCache.m {
		if e.f != nil || e.done {
			t.Error("a corrupt layer must be deleted and not marked complete")
		}
	}
	fetchCache.Unlock()
}

func zerosLayer(t *testing.T, n int) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "zeros", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(n)})
	tw.Write(make([]byte, n))
	tw.Close()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func readAllOf(t *testing.T, l v1.Layer) []byte {
	t.Helper()
	r, err := openLayer(l)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A small compressed layer that expands a lot (zeros) must not fill the disk:
// above the per-layer cap the layer is streamed directly, bytes identical.
func TestFetchCacheCapsUncompressedBytesPerLayer(t *testing.T) {
	defer ReleaseFetchCache()
	t.Setenv("CTRSP_FETCH_CACHE_MAX_LAYER_BYTES", "65536")
	zl := zerosLayer(t, 5<<20)
	f := &fakeRemoteLayer{Layer: zl}
	l := remoteLike(t, f)
	rc, _ := zl.Uncompressed()
	want, _ := io.ReadAll(rc)
	for i := 0; i < 2; i++ {
		if got := readAllOf(t, l); !bytes.Equal(got, want) {
			t.Fatalf("read %d differs (%d vs %d bytes)", i, len(got), len(want))
		}
	}
	if fetchTotal.Load() != 0 {
		t.Errorf("stored bytes after the bypass = %d, want 0", fetchTotal.Load())
	}
	fetchCache.Lock()
	for _, e := range fetchCache.m {
		if !e.bypass || e.f != nil {
			t.Error("the layer must be in bypass without a temp file")
		}
	}
	fetchCache.Unlock()
}

// The total cap covers all layers of a build.
func TestFetchCacheCapsTotalBytes(t *testing.T) {
	defer ReleaseFetchCache()
	t.Setenv("CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES", "1200000")
	var ls []v1.Layer
	for i := 0; i < 3; i++ {
		zl := zerosLayer(t, 600_000+i) // distinct layers, 600 kB each
		ls = append(ls, remoteLike(t, &fakeRemoteLayer{Layer: zl}))
	}
	for _, l := range ls {
		readAllOf(t, l)
	}
	if got := fetchTotal.Load(); got > 1_200_000 {
		t.Errorf("stored %d bytes, cap is 1200000", got)
	}
	cached := 0
	fetchCache.Lock()
	for _, e := range fetchCache.m {
		if !e.bypass {
			cached++
		}
	}
	fetchCache.Unlock()
	if cached != 1 {
		t.Errorf("%d layers cached, want 1 (the others bypass the total cap)", cached)
	}
}

// A failing disk (ENOSPC) never lets a partial file be served as complete: the
// layer falls back to direct streaming with identical bytes.
func TestFetchCacheDiskErrorFallsBackToStreaming(t *testing.T) {
	defer ReleaseFetchCache()
	old := fetchWriteAt
	defer func() { fetchWriteAt = old }()
	writes := 0
	fetchWriteAt = func(f *os.File, b []byte, off int64) error {
		writes++
		if writes > 1 {
			return syscall.ENOSPC
		}
		_, err := f.WriteAt(b, off)
		return err
	}
	zl := zerosLayer(t, 2<<20) // several 256 KiB chunks
	l := remoteLike(t, &fakeRemoteLayer{Layer: zl})
	rc, _ := zl.Uncompressed()
	want, _ := io.ReadAll(rc)
	if got := readAllOf(t, l); !bytes.Equal(got, want) {
		t.Fatalf("bytes differ after a disk error (%d vs %d)", len(got), len(want))
	}
	if fetchTotal.Load() != 0 {
		t.Errorf("stored bytes = %d, want 0 after the fallback", fetchTotal.Load())
	}
}
