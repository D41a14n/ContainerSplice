// Package image is the ContainerSplice image engine: read a base image, append one
// deterministic file layer, change the config, and write the result to a registry
// or an OCI layout directory. It is a thin layer over go-containerregistry (D-012);
// base layers are never unpacked and never re-uploaded.
package image

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// WriteTarball writes img to path as a `docker load` tarball (manifest.json
// format). Each tag name becomes a RepoTags entry; without tags the image
// loads untagged. Digest references in names are skipped (Docker cannot tag
// by digest).
func WriteTarball(img v1.Image, path string, names ...string) error {
	img, err := ToOCI(img)
	if err != nil {
		return err
	}
	refs := map[name.Reference]v1.Image{}
	for _, n := range names {
		r, err := name.ParseReference(n)
		if err != nil {
			return err
		}
		if t, ok := r.(name.Tag); ok {
			refs[t] = img
		}
	}
	if len(refs) == 0 {
		d, err := img.Digest()
		if err != nil {
			return err
		}
		r, err := name.NewDigest("ctrsp@" + d.String())
		if err != nil {
			return err
		}
		refs[r] = img // a digest reference: written without RepoTags
	}
	return tarball.MultiRefWriteToFile(path, refs)
}

// RemoteOptions control registry access (Open and Push).
type RemoteOptions struct {
	// Platform selects the manifest from a multi-arch index, e.g. "linux/amd64".
	// Empty means linux/amd64.
	Platform string
	// Insecure allows plain HTTP to non-localhost registries.
	Insecure bool
	// Keychain supplies credentials; nil means authn.DefaultKeychain
	// (docker config / credential helpers).
	Keychain authn.Keychain
}

func (o RemoteOptions) nameOpts() []name.Option {
	if o.Insecure {
		return []name.Option{name.Insecure}
	}
	return nil
}

func (o RemoteOptions) remoteOpts() ([]remote.Option, error) {
	kc := o.Keychain
	if kc == nil {
		kc = authn.DefaultKeychain
	}
	plat := o.Platform
	if plat == "" {
		plat = "linux/amd64"
	}
	p, err := v1.ParsePlatform(plat)
	if err != nil {
		return nil, fmt.Errorf("platform %q: %w", plat, err)
	}
	return []remote.Option{remote.WithAuthFromKeychain(kc), remote.WithPlatform(*p)}, nil
}

// DefaultPath is the PATH Docker (BuildKit) writes into the config of an image
// built FROM scratch (D-025): BuildKit's DefaultPathEnvUnix, applied by
// dockerfile2llb to an empty base. Not checked against the BuildKit source in
// this session; the gate run of from-scratch confirms it.
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// scratchImage is the empty image with the config Docker gives a build FROM
// scratch (D-025, KD-005/KD-006): architecture and os from the platform
// (default linux/amd64), WorkingDir "/" and the default PATH. Everything is a
// constant of the platform string, so builds stay deterministic.
func scratchImage(platform string) (v1.Image, error) {
	if platform == "" {
		platform = "linux/amd64"
	}
	p, err := v1.ParsePlatform(platform)
	if err != nil {
		return nil, fmt.Errorf("platform %q: %w", platform, err)
	}
	cf, err := empty.Image.ConfigFile()
	if err != nil {
		return nil, err
	}
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture, cf.Variant, cf.OSVersion = p.OS, p.Architecture, p.Variant, p.OSVersion
	if p.OS == "linux" { // BuildKit sets no PATH for other (Windows) images
		cf.Config.WorkingDir = "/"
		cf.Config.Env = []string{"PATH=" + DefaultPath}
	}
	return mutate.ConfigFile(empty.Image, cf)
}

// IsRegistryRef reports whether Open would fetch ref from a registry (not
// scratch, not a local OCI layout directory). Reading the layers of such an
// image means downloading them (D-025).
func IsRegistryRef(ref string) bool {
	if ref == "" || ref == "scratch" {
		return false
	}
	dir := ref
	if i := strings.LastIndex(ref, "@sha256:"); i > 0 {
		dir = ref[:i]
	}
	if st, err := os.Stat(filepath.Join(dir, "index.json")); err == nil && !st.IsDir() {
		return false
	}
	return true
}

// Open returns the base image named by ref. ref is one of:
//
//   - "scratch" or "": an empty image
//   - a directory containing an OCI layout (index.json), optionally followed by
//     "@sha256:..." to pick an image by digest; without a digest the layout must
//     hold exactly one image
//   - a registry reference (name[:tag] or name@digest)
//
// Registry images are lazy: only the manifest and config are fetched until a
// layer is actually read.
func Open(ref string, opts RemoteOptions) (v1.Image, error) {
	if ref == "" || ref == "scratch" {
		return scratchImage(opts.Platform)
	}
	dir, dig := ref, ""
	if i := strings.LastIndex(ref, "@sha256:"); i > 0 {
		dir, dig = ref[:i], ref[i+1:]
	}
	if st, err := os.Stat(filepath.Join(dir, "index.json")); err == nil && !st.IsDir() {
		return openLayout(dir, dig)
	}
	r, err := name.ParseReference(ref, opts.nameOpts()...)
	if err != nil {
		return nil, fmt.Errorf("base %q is not scratch, an OCI layout dir or a valid reference: %w", ref, err)
	}
	ro, err := opts.remoteOpts()
	if err != nil {
		return nil, err
	}
	key := r.Name() // normalised: "alpine" and "docker.io/library/alpine:latest" are one reference
	if h, ok := resolvedRefs.Load(key); ok {
		r = r.Context().Digest(h.(v1.Hash).String()) // the same image as the first time in this process
	}
	desc, err := remote.Get(r, ro...)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", ref, err)
	}
	resolvedRefs.LoadOrStore(key, desc.Digest)
	img, err := desc.Image() // an index resolves to the child of the build's platform
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", ref, err)
	}
	return img, nil
}

// resolvedRefs records, per normalised registry reference, the digest it
// resolved to the first time Open read it (an index digest when the reference
// names an index). Later Opens of the same reference in this process use that
// digest, so one build never sees two images under one tag, and --provenance
// records what the build used (D-088, review finding on PR #147).
var resolvedRefs sync.Map

// ResolvedDigest returns the digest ref (a registry reference) resolved to in
// this process, resolving it now (and recording it) if no Open has read it yet.
func ResolvedDigest(ref string, opts RemoteOptions) (v1.Hash, error) {
	r, err := name.ParseReference(ref, opts.nameOpts()...)
	if err != nil {
		return v1.Hash{}, err
	}
	if h, ok := resolvedRefs.Load(r.Name()); ok {
		return h.(v1.Hash), nil
	}
	ro, err := opts.remoteOpts()
	if err != nil {
		return v1.Hash{}, err
	}
	desc, err := remote.Head(r, ro...)
	if err != nil {
		return v1.Hash{}, fmt.Errorf("resolve %s: %w", ref, err)
	}
	h, _ := resolvedRefs.LoadOrStore(r.Name(), desc.Digest)
	return h.(v1.Hash), nil
}

func openLayout(dir, dig string) (v1.Image, error) {
	idx, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		return nil, fmt.Errorf("open layout %s: %w", dir, err)
	}
	m, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	if dig == "" {
		if len(m.Manifests) != 1 {
			return nil, fmt.Errorf("layout %s holds %d manifests; select one with %s@sha256:...", dir, len(m.Manifests), dir)
		}
		return idx.Image(m.Manifests[0].Digest)
	}
	h, err := v1.NewHash(dig)
	if err != nil {
		return nil, err
	}
	return idx.Image(h)
}

// WriteLayout writes img into the OCI layout directory dir, creating it if needed
// (an existing layout is appended to). The image is stored with OCI media
// types (ToOCI); its manifest digest therefore differs from the same image
// pushed in Docker format, but is stable for the same inputs.
//
// Each name (an image reference such as "example.com/app:1.0") adds one index
// entry annotated with org.opencontainers.image.ref.name; without names the
// image is appended once, unannotated.
func WriteLayout(img v1.Image, dir string, names ...string) error {
	img, err := ToOCI(img)
	if err != nil {
		return err
	}
	p, err := layout.FromPath(dir)
	if err != nil {
		p, err = layout.Write(dir, empty.Index)
		if err != nil {
			return fmt.Errorf("create layout %s: %w", dir, err)
		}
	}
	if len(names) == 0 {
		return p.AppendImage(img)
	}
	for _, n := range names {
		if err := p.AppendImage(img, layout.WithAnnotations(map[string]string{RefNameAnnotation: n})); err != nil {
			return err
		}
	}
	return nil
}

// RefNameAnnotation is the OCI index annotation that names an image in a layout.
const RefNameAnnotation = "org.opencontainers.image.ref.name"

// Push uploads img to the registry reference ref. Blobs the registry already has
// (including all base layers when pushing next to the base) are skipped or
// cross-repo mounted, not re-uploaded.
func Push(img v1.Image, ref string, opts RemoteOptions) error {
	r, err := name.ParseReference(ref, opts.nameOpts()...)
	if err != nil {
		return err
	}
	ro, err := opts.remoteOpts()
	if err != nil {
		return err
	}
	if img, err = ToOCI(img); err != nil { // same format as WriteLayout, so pushed == layout (D-026)
		return err
	}
	if err := remote.Write(r, img, ro...); err != nil {
		return fmt.Errorf("push %s: %w", ref, err)
	}
	return nil
}
