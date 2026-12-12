package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// SLSA provenance (--provenance, D-088). The statement has the shape docker
// buildx 0.30.1 writes (in-toto Statement v1, SLSA provenance v1, measured on
// the CI machine), but its buildType and builder id are ctrsp's own: it never
// claims to be BuildKit. It holds no timestamps and no invocation id, so the
// same inputs give the same statement and the same index digest (ctrsp's
// reproducibility claim); buildx records startedOn/finishedOn.

const (
	slsaPredicateType = "https://slsa.dev/provenance/v1"
	ctrspBuildType    = "https://containersplice.org/provenance/ctrsp-build/v1"
	ctrspBuilderID    = "https://containersplice.org/ctrsp"
)

// provenanceMode parses a --provenance value: "" or false = none, true or
// mode=min = min, mode=max = max; version=v1 is accepted (the only version).
func provenanceMode(f attestFlag) (string, error) {
	if !f.set || !f.on {
		return "", nil
	}
	if f.val == "true" {
		return "min", nil
	}
	if _, err := parseBoolLike(f.val); err == nil {
		return "min", nil // 1, t, T, TRUE, ...
	}
	mode := "min"
	for _, kv := range strings.Split(f.val, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case k == "mode" && (v == "min" || v == "max"):
			mode = v
		case k == "version" && v == "v1":
		default:
			return "", fmt.Errorf("%q: supported are true, mode=min, mode=max (and version=v1)", f.val)
		}
	}
	return mode, nil
}

func parseBoolLike(s string) (bool, error) {
	switch s {
	case "1", "t", "T", "TRUE", "true", "True":
		return true, nil
	}
	return false, fmt.Errorf("not true")
}

// provInput is what one platform's statement is built from.
type provInput struct {
	Mode         string
	File         string // the Dockerfile as given to -f
	Source       []byte // its content
	CtxDir       string
	BuildArgs    map[string]string
	Target       string
	Platform     string // as given ("" = default)
	Names        []string
	Plan         *dockerfile.Plan
	Contexts     map[string]dockerfile.BuildContext
	Remote       image.RemoteOptions
	CtrspVersion string
}

type slsaStatement struct {
	Type          string        `json:"_type"`
	PredicateType string        `json:"predicateType"`
	Subject       []slsaSubject `json:"subject"`
	Predicate     slsaPredicate `json:"predicate"`
}

type slsaSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

type slsaPredicate struct {
	BuildDefinition struct {
		BuildType            string           `json:"buildType"`
		ExternalParameters   map[string]any   `json:"externalParameters"`
		InternalParameters   map[string]any   `json:"internalParameters"`
		ResolvedDependencies []slsaDependency `json:"resolvedDependencies,omitempty"`
	} `json:"buildDefinition"`
	RunDetails struct {
		Builder  map[string]string `json:"builder"`
		Metadata map[string]any    `json:"metadata"`
	} `json:"runDetails"`
}

type slsaDependency struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest"`
}

// provenanceStatement returns the statement for img (the final image of one
// platform, after labels and annotations).
func provenanceStatement(img v1.Image, in provInput) (image.Statement, error) {
	d, err := img.Digest()
	if err != nil {
		return image.Statement{}, err
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return image.Statement{}, err
	}
	plat := normPlatform(cf.Platform())
	st := slsaStatement{Type: "https://in-toto.io/Statement/v1", PredicateType: slsaPredicateType, Subject: []slsaSubject{}}
	for _, n := range in.Names { // one subject per name, as buildx; none without names
		st.Subject = append(st.Subject, slsaSubject{Name: subjectName(n, plat), Digest: map[string]string{"sha256": d.Hex}})
	}
	p := &st.Predicate
	p.BuildDefinition.BuildType = ctrspBuildType
	req := map[string]any{"frontend": "ctrsp"}
	if in.Target != "" {
		req["target"] = in.Target
	}
	if len(in.Contexts) > 0 {
		var names []string
		for _, bc := range in.Contexts {
			names = append(names, bc.Name)
		}
		sort.Strings(names)
		req["contexts"] = names
	}
	ip := map[string]any{"targetPlatform": plat, "ctrspVersion": in.CtrspVersion}
	if in.Mode == "max" { // build args can hold secrets: only in max, as buildx
		args := map[string]string{}
		for k, v := range in.BuildArgs {
			args["build-arg:"+k] = v
		}
		if len(args) > 0 {
			req["args"] = args
		}
		sum := sha256.Sum256(in.Source)
		ip["dockerfileDigest"] = "sha256:" + hex.EncodeToString(sum[:])
	}
	p.BuildDefinition.ExternalParameters = map[string]any{
		"configSource": map[string]string{"path": configPath(in.File, in.CtxDir)},
		"request":      req,
	}
	p.BuildDefinition.InternalParameters = ip
	deps, err := resolvedDependencies(in, plat)
	if err != nil {
		return image.Statement{}, err
	}
	p.BuildDefinition.ResolvedDependencies = deps
	p.RunDetails.Builder = map[string]string{"id": ctrspBuilderID}
	p.RunDetails.Metadata = map[string]any{} // no timestamps, no invocation id: reproducible
	b, err := json.Marshal(st)
	if err != nil {
		return image.Statement{}, err
	}
	return image.Statement{PredicateType: slsaPredicateType, JSON: b}, nil
}

func isLayoutDir(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "index.json"))
	return err == nil && !st.IsDir()
}

// subjectName is the subject name buildx writes for an image name: the
// same package URL as for a dependency (refToPURL).
func subjectName(ref, plat string) string {
	u, err := refToPURL(ref, plat)
	if err != nil {
		return "pkg:docker/" + ref + "?platform=" + url.PathEscape(plat)
	}
	return u
}

// refToPURL is BuildKit's util/purl.RefToPURL (v0.34.1, the code buildx 0.30.1
// runs), rewritten on go-containerregistry: pkg:docker/<familiar name>, then
// @<tag> (latest for a reference without tag or digest; none for a bare digest
// reference), then the qualifiers digest=<d> (only if the reference has a
// digest) and platform=<normalised platform>, escaped as packageurl-go does.
// The familiar name drops docker.io and library/: "alpine", "user/app",
// "localhost:5000/base" (review finding on PR #147).
func refToPURL(ref, plat string) (string, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return "", err
	}
	version, q := "", ""
	switch t := r.(type) {
	case name.Tag:
		version = t.TagStr() // go-containerregistry already defaults to latest, as reference.TagNameOnly
	case name.Digest:
		before := strings.SplitN(ref, "@", 2)[0] // name:tag@digest keeps its tag
		if i := strings.LastIndex(before, ":"); i > strings.LastIndex(before, "/") {
			version = before[i+1:]
		}
		q = "digest=" + url.PathEscape(t.DigestStr()) + "&"
	}
	var segs []string
	for _, s := range strings.Split(familiarName(r.Context()), "/") {
		segs = append(segs, url.PathEscape(s))
	}
	u := "pkg:docker/" + strings.Join(segs, "/")
	if version != "" {
		u += "@" + url.PathEscape(version)
	}
	return u + "?" + q + "platform=" + url.PathEscape(plat), nil
}

// familiarName is reference.FamiliarName: Docker Hub repositories without the
// registry, and official images without library/.
func familiarName(repo name.Repository) string {
	if repo.RegistryStr() != name.DefaultRegistry && repo.RegistryStr() != "docker.io" {
		return repo.Name()
	}
	n := repo.RepositoryStr()
	if rest, ok := strings.CutPrefix(n, "library/"); ok && !strings.Contains(rest, "/") {
		return rest
	}
	return n
}

// normPlatform is containerd's platforms.Normalize then Format, as BuildKit
// writes platforms: arm64 drops the v8 variant, arm without variant is v7.
func normPlatform(p *v1.Platform) string {
	if p == nil {
		return ""
	}
	arch, variant := p.Architecture, p.Variant
	switch arch {
	case "aarch64":
		arch = "arm64"
	case "x86_64", "x86-64":
		arch, variant = "amd64", ""
	case "i386":
		arch, variant = "386", ""
	}
	switch arch {
	case "arm64":
		if variant == "8" || variant == "v8" {
			variant = ""
		}
	case "arm":
		switch variant {
		case "", "7":
			variant = "v7"
		case "5", "6", "8":
			variant = "v" + variant
		}
	}
	out := p.OS + "/" + arch
	if variant != "" {
		out += "/" + variant
	}
	return out
}

// configPath is the Dockerfile path relative to the context, as buildx records
// "Dockerfile"; outside the context only its base name; "stdin" for -f -.
func configPath(file, ctxDir string) string {
	if file == "stdin" {
		return file
	}
	if rel, err := filepath.Rel(ctxDir, file); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	// one path can be resolved (physicalDir) and the other as typed: compare both resolved
	resolved := func(dir string) string {
		if abs, err := filepath.Abs(dir); err == nil {
			if r, err := filepath.EvalSymlinks(abs); err == nil {
				return r
			}
		}
		return dir
	}
	f := filepath.Join(resolved(dirOfFile(file)), filepath.Base(file))
	if rel, err := filepath.Rel(resolved(ctxDir), f); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(file)
}

// resolvedDependencies lists the external images the output stage was built
// from: the FROM bases of the stages it needs (image contexts included) and the
// image contexts its COPY --from steps read, each with the digest its
// reference resolved to during the build (image.ResolvedDigest: an index
// digest for a multi-platform base), in BuildKit's package URL form (refToPURL). An
// OCI layout base is recorded as oci-layout:<directory name> with the digest of
// the image used. Directory contexts and the build
// context itself are not listed (buildx does not list local sources either).
func resolvedDependencies(in provInput, plat string) ([]slsaDependency, error) {
	tgt := len(in.Plan.Stages) - 1
	for i, st := range in.Plan.Stages {
		if in.Target != "" && st.Name != "" && strings.EqualFold(st.Name, in.Target) {
			tgt = i
		}
	}
	need := neededStages(in.Plan, tgt)
	seen := map[string]bool{}
	var out []slsaDependency
	add := func(ref string) error {
		var uri string
		var d v1.Hash
		if dir := strings.SplitN(ref, "@sha256:", 2)[0]; isLayoutDir(dir) {
			img, err := image.Open(ref, in.Remote)
			if err != nil {
				return fmt.Errorf("provenance: %s: %w", ref, err)
			}
			if d, err = img.Digest(); err != nil {
				return err
			}
			uri = "oci-layout:" + filepath.Base(dir) + "?digest=" + d.String()
		} else {
			// the digest the reference resolved to when the build read it: an index
			// digest for a multi-platform base, as buildx records it
			var err error
			if d, err = image.ResolvedDigest(ref, in.Remote); err != nil {
				return fmt.Errorf("provenance: %w", err)
			}
			if uri, err = refToPURL(ref, plat); err != nil {
				return err
			}
		}
		if !seen[uri] {
			seen[uri] = true
			out = append(out, slsaDependency{URI: uri, Digest: map[string]string{"sha256": d.Hex}})
		}
		return nil
	}
	for i, st := range in.Plan.Stages {
		if !need[i] {
			continue
		}
		if st.BaseStage < 0 && !st.Scratch && st.ContextDir == "" {
			if err := add(st.Base); err != nil {
				return nil, err
			}
		}
		for _, step := range st.Steps {
			if c, ok := step.(dockerfile.CopyStep); ok && c.FromContext != "" {
				if bc := in.Contexts[c.FromContext]; bc.Image != "" {
					if err := add(bc.Image); err != nil {
						return nil, err
					}
				}
			} else if ok && c.FromImage != "" {
				if err := add(c.FromImage); err != nil {
					return nil, err
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	return out, nil
}
