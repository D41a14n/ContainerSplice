package image

import (
	"compress/gzip"
	"crypto/sha256"
	"hash"
	"io"
	"os"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// fileLayer is a gzip layer spooled to a temp file in a single streaming pass
// (tar -> sha256(diffID) -> gzip -> sha256(digest) -> file). Nothing is
// compressed or hashed a second time on push.
type fileLayer struct {
	path   string
	digest v1.Hash
	diffID v1.Hash
	size   int64
	mt     types.MediaType // zero means DockerLayer
	stats  LayerStats      // what the layer holds (history comment, D-141)
}

func (l *fileLayer) Digest() (v1.Hash, error) { return l.digest, nil }
func (l *fileLayer) DiffID() (v1.Hash, error) { return l.diffID, nil }
func (l *fileLayer) Size() (int64, error)     { return l.size, nil }
func (l *fileLayer) MediaType() (types.MediaType, error) {
	if l.mt == "" {
		return types.DockerLayer, nil
	}
	return l.mt, nil
}
func (l *fileLayer) Compressed() (io.ReadCloser, error) { return os.Open(l.path) }

func (l *fileLayer) Uncompressed() (io.ReadCloser, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &gzCloser{zr, f}, nil
}

type gzCloser struct {
	*gzip.Reader
	f *os.File
}

func (g *gzCloser) Close() error { g.Reader.Close(); return g.f.Close() }

// Release deletes the temp files backing layers created by AppendFiles. Call
// it after Push / WriteLayout; the image must not be read afterwards.
func Release(img v1.Image) error {
	defer ReleaseFetchCache() // the per-build layer cache lives as long as the image
	layers, err := img.Layers()
	if err != nil {
		return err
	}
	var first error
	for _, l := range layers {
		if fl, ok := l.(*fileLayer); ok {
			if err := os.Remove(fl.path); err != nil && first == nil && !os.IsNotExist(err) {
				first = err
			}
		}
	}
	return first
}

type countHash struct {
	h hash.Hash
	n int64
}

func newCountHash() *countHash { return &countHash{h: sha256.New()} }
func (c *countHash) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return c.h.Write(p)
}
