package image

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const (
	smallFile  = 128 << 10 // files up to this size are prefetched by workers
	windowSize = 128       // max prefetched files in flight (bounds memory to ~16 MiB)
)

type future struct {
	e    *entry
	data []byte
	err  error
	done chan struct{}
}

// prefetch reads small regular files on a few goroutines but hands them back in
// tar order. Large files are streamed by the consumer with a bounded buffer.
func prefetch(names []string, entries map[string]*entry, stop <-chan struct{}) <-chan *future {
	order := make(chan *future, windowSize)
	jobs := make(chan *future, windowSize)
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				f.data, f.err = os.ReadFile(f.e.src)
				if f.err == nil && int64(len(f.data)) != f.e.size {
					f.err = fmt.Errorf("%s changed while reading (%d != %d bytes)", f.e.src, len(f.data), f.e.size)
				}
				close(f.done)
			}
		}()
	}
	go func() {
		defer func() { close(jobs); wg.Wait(); close(order) }()
		for _, n := range names {
			e := entries[n]
			f := &future{e: e, done: make(chan struct{})}
			small := e.typ == tar.TypeReg && e.size > 0 && e.size <= smallFile
			if !small {
				close(f.done)
			}
			select {
			case order <- f:
			case <-stop:
				return
			}
			if small {
				select {
				case jobs <- f:
				case <-stop:
					return
				}
			}
		}
	}()
	return order
}

// buildLayer streams the sorted entries into a gzip temp file in one pass.
func buildLayer(names []string, entries map[string]*entry, mt time.Time, level int) (_ *fileLayer, err error) {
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
	gz, err := gzip.NewWriterLevel(io.MultiWriter(bw, digest), level) // empty gzip header: no name, no mtime
	if err != nil {
		return nil, err
	}
	diff := newCountHash()
	tw := tar.NewWriter(io.MultiWriter(gz, diff))

	stop := make(chan struct{})
	defer close(stop)
	buf := make([]byte, 128<<10)
	var st LayerStats
	for fu := range prefetch(names, entries, stop) {
		e := fu.e
		h := &tar.Header{
			Typeflag: e.typ, Name: e.name, Mode: e.mode, Uid: e.uid, Gid: e.gid,
			ModTime: mt, Format: tar.FormatGNU,
		}
		switch e.typ {
		case tar.TypeDir:
			h.Name += "/"
		case tar.TypeSymlink:
			h.Linkname = e.link
		case tar.TypeReg:
			h.Size = e.size
		}
		if err = tw.WriteHeader(h); err != nil {
			return nil, err
		}
		st.add(h.Typeflag, h.Size)
		if e.typ != tar.TypeReg {
			continue
		}
		<-fu.done
		if fu.err != nil {
			return nil, fu.err
		}
		if fu.data != nil {
			_, err = tw.Write(fu.data)
		} else {
			err = copyFile(tw, e, buf)
		}
		if err != nil {
			return nil, err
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

func hexOf(c *countHash) string { return fmt.Sprintf("%x", c.h.Sum(nil)) }

func copyFile(tw *tar.Writer, e *entry, buf []byte) error {
	f, err := os.Open(e.src)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.CopyBuffer(tw, struct{ io.Reader }{f}, buf) // bounded buffer
	if err != nil {
		return err
	}
	if n != e.size {
		return fmt.Errorf("%s changed while reading (%d != %d bytes)", e.src, n, e.size)
	}
	return nil
}
