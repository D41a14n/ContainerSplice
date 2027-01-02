package image

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// LayerStats counts what a layer written by ctrsp holds (D-141): regular
// files, directories, symlinks and hard links, and the bytes of the regular
// files' contents.
type LayerStats struct {
	Files, Dirs, Symlinks, Links int
	Bytes                        int64
}

func (s *LayerStats) add(typ byte, size int64) {
	switch typ {
	case '0', '\x00': // tar.TypeReg, tar.TypeRegA
		s.Files++
		s.Bytes += size
	case '5': // tar.TypeDir
		s.Dirs++
	case '2': // tar.TypeSymlink
		s.Symlinks++
	case '1': // tar.TypeLink
		s.Links++
	}
}

// StatsOf returns the counts of a layer that ctrsp wrote in this build; ok is
// false for any other layer (a base layer, a layer from another tool).
func StatsOf(l v1.Layer) (LayerStats, bool) {
	if fl, ok := l.(*fileLayer); ok {
		return fl.stats, true
	}
	return LayerStats{}, false
}

// WithoutAnnotations returns img with the manifest annotations and subject of
// the image it came from removed. A base image's annotations describe the base
// (its version, revision, source); copied into the new image they would claim
// that the new image is the base (D-141). Layers and config are unchanged.
func WithoutAnnotations(img v1.Image) v1.Image { return &noAnnotations{Image: img} }

type noAnnotations struct{ v1.Image }

func (n *noAnnotations) Manifest() (*v1.Manifest, error) {
	m, err := n.Image.Manifest()
	if err != nil {
		return nil, err
	}
	m = m.DeepCopy()
	m.Annotations, m.Subject = nil, nil
	return m, nil
}

func (n *noAnnotations) RawManifest() ([]byte, error) {
	m, err := n.Manifest()
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

func (n *noAnnotations) Digest() (v1.Hash, error) {
	b, err := n.RawManifest()
	if err != nil {
		return v1.Hash{}, err
	}
	h, _, err := v1.SHA256(bytes.NewReader(b))
	return h, err
}

// SetHistory replaces the history entries after the first keep entries (the
// base's) with add, and sets the config's creation time. The entries of add
// that are not empty_layer must match, one for one, the layers added on top of
// the first baseLayers layers: a mismatch is an error, never a wrong history.
func SetHistory(img v1.Image, keep, baseLayers int, add []v1.History, created time.Time) (v1.Image, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cf = cf.DeepCopy()
	if keep > len(cf.History) {
		return nil, fmt.Errorf("history: keep %d of %d entries", keep, len(cf.History))
	}
	ls, err := img.Layers()
	if err != nil {
		return nil, err
	}
	withLayer := 0
	for _, h := range add {
		if !h.EmptyLayer {
			withLayer++
		}
	}
	if withLayer != len(ls)-baseLayers {
		return nil, fmt.Errorf("history: %d entries with a layer for %d added layers", withLayer, len(ls)-baseLayers)
	}
	cf.History = append(append([]v1.History(nil), cf.History[:keep]...), add...)
	cf.Created = v1.Time{Time: created}
	return mutate.ConfigFile(img, cf)
}
