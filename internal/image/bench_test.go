package image

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// benchTree generates 5000 files of 10 KB of (incompressible) pseudo-random
// data, 50 MB in total, in 50 directories.
func benchTree(b *testing.B) string {
	b.Helper()
	root := b.TempDir()
	rng := rand.New(rand.NewSource(1))
	buf := make([]byte, 10_000)
	for i := 0; i < 5000; i++ {
		rng.Read(buf)
		p := filepath.Join(root, fmt.Sprintf("d%02d", i%50), fmt.Sprintf("f%04d.bin", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, buf, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	return root
}

func benchRegistry(b *testing.B) (string, v1.Image) {
	b.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	b.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	base, err := random.Image(1<<20, 2)
	if err != nil {
		b.Fatal(err)
	}
	ref, _ := name.ParseReference(host + "/base:v1")
	if err := remote.Write(ref, base); err != nil {
		b.Fatal(err)
	}
	return host, base
}

// BenchmarkAppendPush: our AppendFiles + push (remote base, in-process registry).
func BenchmarkAppendPush(b *testing.B) {
	tree := benchTree(b)
	host, _ := benchRegistry(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		base, err := Open(host+"/base:v1", RemoteOptions{})
		if err != nil {
			b.Fatal(err)
		}
		img, err := AppendFiles(base, []FileSpec{{Src: tree, Dest: "/app"}}, AppendOptions{})
		if err != nil {
			b.Fatal(err)
		}
		if err := Push(img, fmt.Sprintf("%s/out:v%d", host, i), RemoteOptions{}); err != nil {
			b.Fatal(err)
		}
		Release(img)
	}
}

// BenchmarkAppendOnlyGzip6 is the old default level, for the ablation.
func BenchmarkAppendOnlyGzip6(b *testing.B) {
	tree := benchTree(b)
	base, _ := random.Image(1<<20, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := AppendFiles(base, []FileSpec{{Src: tree, Dest: "/app"}}, AppendOptions{GzipLevel: 6})
		if err != nil {
			b.Fatal(err)
		}
		Release(img)
	}
}

// BenchmarkAppendOnly: layer construction only (no push).
func BenchmarkAppendOnly(b *testing.B) {
	tree := benchTree(b)
	base, _ := random.Image(1<<20, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := AppendFiles(base, []FileSpec{{Src: tree, Dest: "/app"}}, AppendOptions{})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := img.Digest(); err != nil {
			b.Fatal(err)
		}
		l, _ := img.Layers()
		if _, err := l[len(l)-1].Digest(); err != nil {
			b.Fatal(err)
		}
		Release(img)
	}
}

// BenchmarkReferenceGGCR mimics `crane append -f layer.tar`: tar the tree
// (unsorted walk order, as `tar` would), wrap it with ggcr's tarball.LayerFromFile
// (gzip BestSpeed), append and push. This is the reference we compare against.
func BenchmarkReferenceGGCR(b *testing.B) {
	tree := benchTree(b)
	host, _ := benchRegistry(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tf := filepath.Join(b.TempDir(), "layer.tar")
		f, _ := os.Create(tf)
		tw := tar.NewWriter(f)
		_ = filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == tree {
				return err
			}
			rel, _ := filepath.Rel(tree, p)
			info, _ := d.Info()
			h, _ := tar.FileInfoHeader(info, "")
			h.Name = "app/" + filepath.ToSlash(rel)
			if d.IsDir() {
				h.Name += "/"
			}
			_ = tw.WriteHeader(h)
			if !d.IsDir() {
				in, _ := os.Open(p)
				_, _ = io.Copy(tw, in)
				in.Close()
			}
			return nil
		})
		tw.Close()
		f.Close()
		layer, err := tarball.LayerFromFile(tf)
		if err != nil {
			b.Fatal(err)
		}
		base, err := Open(host+"/base:v1", RemoteOptions{})
		if err != nil {
			b.Fatal(err)
		}
		img, err := mutate.AppendLayers(base, layer)
		if err != nil {
			b.Fatal(err)
		}
		if err := Push(img, fmt.Sprintf("%s/ref:v%d", host, i), RemoteOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}
