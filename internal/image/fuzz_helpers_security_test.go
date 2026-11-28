package image

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Shared helpers for the fuzz and security tests (docs/SECURITY-HARDENING.md).

// A small vocabulary maximises collisions between layers, which is where merge
// bugs live. Hostile spellings (dot segments, absolute, empty) are included on purpose.
var fzNames = []string{
	"a", "a/b", "a/b/c", "b", "b/c", "a/c", "c", "d/e/f", "d", "d/e",
	"./a", "/a", "a/", "a//b", "a/./b", "x y", "a/b/c/d/e/f/g",
}

// fzHostile are names that cleanLayerName must refuse or normalise.
var fzHostile = []string{"../a", "a/../b", "a/b/../../../c", "..", "/..", "a/..", "a\x00b", "\\..\\a", "a\\b"}

const fzCanaryContent = "CANARY-SECRET-must-never-be-read-1b9f"

var fzCanary struct {
	sync.Once
	dir, file string
}

// fzCanaryFile returns a file OUTSIDE every tree used by the fuzz targets; its
// content must never appear in any produced layer.
func fzCanaryFile() string {
	fzCanary.Do(func() {
		d, err := os.MkdirTemp("", "cf-canary-")
		if err != nil {
			panic(err)
		}
		fzCanary.dir = d
		fzCanary.file = filepath.Join(d, "canary.txt")
		if err := os.WriteFile(fzCanary.file, []byte(fzCanaryContent), 0o644); err != nil {
			panic(err)
		}
	})
	return fzCanary.file
}

type fzReader struct {
	b []byte
	i int
}

func (r *fzReader) next() byte {
	if r.i >= len(r.b) {
		return 0
	}
	c := r.b[r.i]
	r.i++
	return c
}
func (r *fzReader) more() bool { return r.i < len(r.b) }
func (r *fzReader) pick(v []string) string {
	return v[int(r.next())%len(v)]
}

type fzEnt struct {
	name, link string
	typ        byte
	mode       int64
	body       string
}

// fzDecode turns fuzz bytes into up to 4 layers of entries.
func fzDecode(data []byte, hostile bool) [][]fzEnt {
	r := &fzReader{b: data}
	var layers [][]fzEnt
	names := fzNames
	if hostile {
		names = append(append([]string{}, fzNames...), fzHostile...)
	}
	targets := append(append([]string{}, names...), "../a", "/etc/passwd", "../../../../etc/shadow", "a", ".", "/", fzCanaryFile(), "..")
	for len(layers) < 4 && r.more() {
		var l []fzEnt
		n := int(r.next()) % 12
		for k := 0; k < n && r.more(); k++ {
			kind := r.next() % 11
			name := r.pick(names)
			mode := int64(r.next()) << 4 & 0o7777
			switch kind {
			case 0:
				l = append(l, fzEnt{name: name, typ: tar.TypeReg, mode: mode})
			case 1:
				l = append(l, fzEnt{name: name, typ: tar.TypeDir, mode: mode})
			case 2:
				l = append(l, fzEnt{name: name, typ: tar.TypeSymlink, link: r.pick(targets)})
			case 3:
				l = append(l, fzEnt{name: name, typ: tar.TypeLink, link: r.pick(targets)})
			case 4: // whiteout of a name
				l = append(l, fzEnt{name: path.Join(path.Dir(name), ".wh."+path.Base(name)), typ: tar.TypeReg})
			case 5: // opaque directory
				l = append(l, fzEnt{name: path.Join(name, ".wh..wh..opq"), typ: tar.TypeReg})
			case 6:
				l = append(l, fzEnt{name: name, typ: tar.TypeFifo, mode: mode})
			case 7:
				l = append(l, fzEnt{name: path.Join(path.Dir(name), ".wh..wh.plnk"), typ: tar.TypeDir})
			case 8:
				l = append(l, fzEnt{name: name, typ: tar.TypeReg, mode: mode, body: "body-" + name})
			case 9:
				l = append(l, fzEnt{name: name, typ: tar.TypeChar, mode: mode})
			default:
				l = append(l, fzEnt{name: name + "/", typ: tar.TypeDir, mode: 0o755})
			}
		}
		layers = append(layers, l)
	}
	return layers
}

// fzLayerOf builds one layer; it reports an error (instead of failing) when the
// tar writer itself refuses an entry, so the caller can skip that input.
func fzLayerOf(es []fzEnt) (v1.Layer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link, Format: tar.FormatPAX}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if e.typ == tar.TypeReg && e.body != "" {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	return tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		tarball.WithMediaType(types.DockerLayer))
}

func fzImageOf(layers [][]fzEnt) (v1.Image, error) {
	img := v1.Image(empty.Image)
	for _, es := range layers {
		l, err := fzLayerOf(es)
		if err != nil {
			return nil, err
		}
		if img, err = mutate.AppendLayers(img, l); err != nil {
			return nil, err
		}
	}
	return img, nil
}

// fzReadTop returns every entry (with body) of the top layer.
func fzReadTop(img v1.Image) ([]tarEntry, error) {
	ls, err := img.Layers()
	if err != nil || len(ls) == 0 {
		return nil, err
	}
	rc, err := ls[len(ls)-1].Uncompressed()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var out []tarEntry
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		b, _ := io.ReadAll(tr)
		out = append(out, tarEntry{*h, string(b)})
	}
}

// fzCheckTarName enforces what a consumer needs: a clean, relative, NUL-free
// name that cannot climb out of the extraction root.
func fzCheckTarName(n string) error {
	if n == "" {
		return fmt.Errorf("empty name")
	}
	if strings.ContainsRune(n, 0) {
		return fmt.Errorf("NUL in name %q", n)
	}
	if strings.HasPrefix(n, "/") {
		return fmt.Errorf("absolute name %q", n)
	}
	for _, seg := range strings.Split(strings.TrimSuffix(n, "/"), "/") {
		switch seg {
		case "..":
			return fmt.Errorf("'..' segment in %q", n)
		case "", ".":
			return fmt.Errorf("empty or '.' segment in %q", n)
		}
	}
	return nil
}

// fzCheckLayer validates a produced layer: names, hard-link targets, no canary bytes.
func fzCheckLayer(es []tarEntry, under string) error {
	seen := map[string]byte{}
	for _, e := range es {
		n := e.hdr.Name
		if err := fzCheckTarName(n); err != nil {
			return err
		}
		if under != "" && !(strings.TrimSuffix(n, "/") == under || strings.HasPrefix(n, under+"/")) {
			return fmt.Errorf("entry %q is not below %q", n, under)
		}
		if strings.Contains(e.body, fzCanaryContent) {
			return fmt.Errorf("canary content leaked into %q", n)
		}
		if e.hdr.Mode&^0o7777 != 0 {
			return fmt.Errorf("%q: mode %o has bits above 07777", n, e.hdr.Mode)
		}
		if e.hdr.Typeflag == tar.TypeLink {
			if err := fzCheckTarName(e.hdr.Linkname); err != nil {
				return fmt.Errorf("hard link %q: %w", n, err)
			}
			if seen[e.hdr.Linkname] != tar.TypeReg {
				return fmt.Errorf("hard link %q -> %q: target is not an earlier regular file", n, e.hdr.Linkname)
			}
		}
		seen[strings.TrimSuffix(n, "/")] = e.hdr.Typeflag
	}
	return nil
}
