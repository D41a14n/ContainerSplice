package image

import (
	"fmt"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// NewIndex returns an OCI image index holding imgs in the given order (the
// order of --platform). Every image is stored with OCI media types (ToOCI,
// D-026) and its descriptor carries the platform from its own config, so the
// index says what the images really are, not what was asked for.
// The result is deterministic: same images, same order, same digest.
func NewIndex(imgs []v1.Image) (v1.ImageIndex, error) {
	return NewIndexWithAttestations(imgs, nil)
}

// WriteLayoutIndex appends idx to the OCI layout directory dir (created if
// needed), once per name with an org.opencontainers.image.ref.name
// annotation, or once unannotated without names.
func WriteLayoutIndex(idx v1.ImageIndex, dir string, names ...string) error {
	p, err := layout.FromPath(dir)
	if err != nil {
		p, err = layout.Write(dir, empty.Index)
		if err != nil {
			return fmt.Errorf("create layout %s: %w", dir, err)
		}
	}
	if len(names) == 0 {
		return p.AppendIndex(idx)
	}
	for _, n := range names {
		if err := p.AppendIndex(idx, layout.WithAnnotations(map[string]string{RefNameAnnotation: n})); err != nil {
			return err
		}
	}
	return nil
}

// PushIndex uploads idx and all its images to ref.
func PushIndex(idx v1.ImageIndex, ref string, opts RemoteOptions) error {
	r, err := name.ParseReference(ref, opts.nameOpts()...)
	if err != nil {
		return err
	}
	ro, err := opts.remoteOpts()
	if err != nil {
		return err
	}
	if err := remote.WriteIndex(r, idx, ro...); err != nil {
		return fmt.Errorf("push %s: %w", ref, err)
	}
	return nil
}
