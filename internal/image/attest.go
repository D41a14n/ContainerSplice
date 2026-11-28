package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Attestations in the layout docker buildx writes (measured with buildx 0.30.1,
// D-088): each image of an index gets one "attestation manifest", an OCI
// manifest with artifactType application/vnd.docker.attestation.manifest.v1+json,
// the OCI empty config, one in-toto statement layer and a subject pointing at
// the image. Its index descriptor has platform unknown/unknown and the
// annotations vnd.docker.reference.type=attestation-manifest and
// vnd.docker.reference.digest=<image manifest digest>, which is how docker,
// buildx imagetools and registries find it.

const (
	attestationArtifactType = "application/vnd.docker.attestation.manifest.v1+json"
	inTotoMediaType         = types.MediaType("application/vnd.in-toto+json")
	emptyConfigMediaType    = types.MediaType("application/vnd.oci.empty.v1+json")
)

// Statement is one in-toto statement for one image of an index.
type Statement struct {
	PredicateType string // e.g. https://slsa.dev/provenance/v1
	JSON          []byte // the whole statement
}

// attestationImage is the attestation manifest of one image: a v1.Image whose
// config is the OCI empty config ("{}") and whose one layer is the statement.
type attestationImage struct {
	manifest []byte
	config   []byte
	layer    v1.Layer
}

var _ partial.CompressedImageCore = (*attestationImage)(nil)

func (a *attestationImage) RawConfigFile() ([]byte, error) { return a.config, nil }
func (a *attestationImage) MediaType() (types.MediaType, error) {
	return types.OCIManifestSchema1, nil
}
func (a *attestationImage) RawManifest() ([]byte, error) { return a.manifest, nil }
func (a *attestationImage) LayerByDigest(h v1.Hash) (partial.CompressedLayer, error) {
	if d, _ := a.layer.Digest(); d == h {
		return a.layer, nil
	}
	return nil, fmt.Errorf("attestation manifest has no layer %s", h)
}

// statementLayer is the statement as an uncompressed blob (media type
// application/vnd.in-toto+json): digest and diffID are the same.
type statementLayer struct {
	b []byte
	h v1.Hash
}

func newStatementLayer(b []byte) *statementLayer {
	sum := sha256.Sum256(b)
	return &statementLayer{b: b, h: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}}
}

func (l *statementLayer) Digest() (v1.Hash, error)            { return l.h, nil }
func (l *statementLayer) DiffID() (v1.Hash, error)            { return l.h, nil }
func (l *statementLayer) Size() (int64, error)                { return int64(len(l.b)), nil }
func (l *statementLayer) MediaType() (types.MediaType, error) { return inTotoMediaType, nil }
func (l *statementLayer) Compressed() (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(l.b)), nil
}
func (l *statementLayer) Uncompressed() (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(l.b)), nil
}

// AttestationManifest builds the attestation manifest for subject (the image
// manifest's descriptor) holding st.
func AttestationManifest(subject v1.Descriptor, st Statement) (v1.Image, error) {
	cfg := []byte("{}")
	cs := sha256.Sum256(cfg)
	layer := newStatementLayer(st.JSON)
	ld, _ := layer.Digest()
	m := v1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		ArtifactType:  attestationArtifactType,
		Config: v1.Descriptor{MediaType: emptyConfigMediaType, Size: int64(len(cfg)), Data: cfg,
			Digest: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(cs[:])}},
		Layers: []v1.Descriptor{{MediaType: inTotoMediaType, Size: int64(len(st.JSON)), Digest: ld,
			Annotations: map[string]string{"in-toto.io/predicate-type": st.PredicateType}}},
		Subject: &v1.Descriptor{MediaType: subject.MediaType, Size: subject.Size, Digest: subject.Digest},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return partial.CompressedToImage(&attestationImage{manifest: raw, config: cfg, layer: layer})
}

// NewIndexWithAttestations is NewIndex plus, for every image i with a
// non-empty statements[i], its attestation manifest right after it (the
// order buildx writes). statements may be nil.
func NewIndexWithAttestations(imgs []v1.Image, statements []Statement) (v1.ImageIndex, error) {
	idx := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	seen := map[string]bool{}
	for i, img := range imgs {
		oci, err := ToOCI(img)
		if err != nil {
			return nil, err
		}
		cf, err := oci.ConfigFile()
		if err != nil {
			return nil, err
		}
		p := cf.Platform()
		if p == nil || p.OS == "" || p.Architecture == "" {
			return nil, fmt.Errorf("image config has no os/architecture; cannot place it in an index")
		}
		if seen[p.String()] {
			return nil, fmt.Errorf("two images for platform %s", p)
		}
		seen[p.String()] = true
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: oci, Descriptor: v1.Descriptor{Platform: p}})
		if i >= len(statements) || len(statements[i].JSON) == 0 {
			continue
		}
		d, err := partial.Descriptor(oci)
		if err != nil {
			return nil, err
		}
		att, err := AttestationManifest(*d, statements[i])
		if err != nil {
			return nil, err
		}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: att, Descriptor: v1.Descriptor{
			Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"},
			Annotations: map[string]string{
				"vnd.docker.reference.type":   "attestation-manifest",
				"vnd.docker.reference.digest": d.Digest.String(),
			},
		}})
	}
	return idx, nil
}
