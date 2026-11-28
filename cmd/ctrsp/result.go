package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// outputSpec is a parsed -o value.
type outputSpec struct {
	tarFile  string // type=docker,dest=FILE: a docker-load tarball
	fsTar    string // type=tar,dest=FILE: the image's filesystem as a tar file (D-082)
	fsDir    string // type=local,dest=DIR: the image's filesystem in a directory (D-082)
	ociDir   string // type=oci,dest=DIR: an OCI layout directory
	registry bool   // type=registry: push, as --push
	name     string // type=registry,name=REF: the destination, as --push=REF
}

// parseOutput reads a buildx-style -o value. Supported: type=docker,dest=FILE,
// type=oci,dest=DIR, type=registry[,name=REF] (D-074), and the filesystem
// exports type=local,dest=DIR and type=tar,dest=FILE (D-082; until D-082
// type=tar was the docker-load tarball). Other types and keys are refused.
func parseOutput(spec string) (outputSpec, error) {
	var typ, dest, nm string
	nameGiven := false
	var o outputSpec
	for _, kv := range strings.Split(spec, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return o, fmt.Errorf("want KEY=VALUE pairs such as type=docker,dest=image.tar")
		}
		switch strings.TrimSpace(k) {
		case "type":
			typ = v
		case "dest":
			dest = v
		case "name":
			nm, nameGiven = v, true
		default:
			return o, fmt.Errorf("unsupported key %q (supported: type, dest; name with type=registry)", k)
		}
	}
	if typ == "" {
		return o, fmt.Errorf("type= is required (docker, oci, registry, local or tar)")
	}
	if typ == "registry" {
		if dest != "" {
			return o, fmt.Errorf("type=registry takes name=REF (or -t names), not dest=")
		}
		if nameGiven && nm == "" {
			return o, fmt.Errorf("name= needs a value: write type=registry,name=REF, or type=registry with -t REF")
		}
		if nm != "" {
			if _, err := name.ParseReference(nm); err != nil {
				return o, fmt.Errorf("name=%q: %v", nm, err)
			}
		}
		return outputSpec{registry: true, name: nm}, nil
	}
	if nm != "" {
		return o, fmt.Errorf("name= is only supported with type=registry")
	}
	if dest == "" {
		return o, fmt.Errorf("dest= is required")
	}
	if dest == "-" {
		return o, fmt.Errorf("dest=- (stdout) is not supported; give a file or directory path")
	}
	switch typ {
	case "docker":
		return outputSpec{tarFile: dest}, nil
	case "tar":
		return outputSpec{fsTar: dest}, nil
	case "local":
		return outputSpec{fsDir: dest}, nil
	case "oci":
		return outputSpec{ociDir: dest}, nil
	default:
		return o, fmt.Errorf("unsupported type %q (supported: docker, oci, registry, local, tar)", typ)
	}
}

// outputNames lists the image names of a build: the --push reference first,
// then every -t name, without duplicates.
func outputNames(push string, tags []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range append([]string{push}, tags...) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// writeResultFiles writes --iidfile (the manifest or index digest d, no
// newline, as docker build) and --metadata-file (the buildx keys ctrsp can
// fill; cfg is nil for a multi-platform index, which has no single config,
// as buildx). Empty paths are skipped.
func writeResultFiles(d v1.Hash, cfg *v1.Hash, iidFile, metaFile string, names []string) error {
	if iidFile != "" {
		if err := os.WriteFile(iidFile, []byte(d.String()), 0o644); err != nil {
			return err
		}
	}
	if metaFile == "" {
		return nil
	}
	meta := map[string]string{"containerimage.digest": d.String()}
	if cfg != nil {
		meta["containerimage.config.digest"] = cfg.String()
	}
	if len(names) > 0 {
		meta["image.name"] = strings.Join(names, ",")
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(metaFile, append(b, '\n'), 0o644)
}
