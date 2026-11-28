package main

import (
	"errors"
	"fmt"
	"strings"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// parseBuildPlan recompiles the ORIGINAL source with actual base metadata before
// expanding child instructions. Discovery is offline; only needed external bases
// are opened. Inherited COPY --from can grow the dependency closure, so repeat
// until stable, retaining exact opened images rather than resolving tags twice.
func parseBuildPlan(source string, opt dockerfile.Options, ropt image.RemoteOptions) (*dockerfile.Plan, map[int]v1.Image, error) {
	opt.ResolveScratchEnv = func(st dockerfile.Stage) ([]string, error) {
		o := ropt
		if st.Platform != "" {
			o.Platform = st.Platform
		}
		scratch, err := image.Open("scratch", o)
		if err != nil {
			return nil, err
		}
		cfg, err := scratch.ConfigFile()
		if err != nil {
			return nil, err
		}
		return cfg.Config.Env, nil
	}
	p, initialErr := dockerfile.ParseWithOptions(strings.NewReader(source), opt)
	bases := map[int]v1.Image{}
	if p == nil || len(p.Stages) == 0 {
		return p, bases, initialErr
	}
	// Authored RUN is never made acceptable by metadata or either skip flag.
	var list dockerfile.ErrorList
	if errors.As(initialErr, &list) {
		for _, e := range list {
			if e.Class == dockerfile.ClassRun {
				return p, bases, initialErr
			}
		}
	}
	needed := neededStages(p, len(p.Stages)-1)
	if initialErr != nil {
		// Missing external ENV can prevent offline dependency resolution. Resolve
		// conservatively rather than silently omitting a required trigger source.
		for i := range needed {
			needed[i] = true
		}
	}
	for pass := 0; pass <= len(needed); pass++ {
		opt.ResolveBase = func(st dockerfile.Stage) (dockerfile.BaseMetadata, error) {
			if st.Index >= len(needed) || !needed[st.Index] {
				return dockerfile.BaseMetadata{}, nil
			}
			img := bases[st.Index]
			if img == nil {
				o := ropt
				if st.Platform != "" {
					o.Platform = st.Platform
				}
				var err error
				img, err = image.Open(st.Base, o)
				if err != nil {
					return dockerfile.BaseMetadata{}, err
				}
				bases[st.Index] = img
			}
			cf, err := img.ConfigFile()
			if err != nil {
				return dockerfile.BaseMetadata{}, err
			}
			return dockerfile.BaseMetadata{Env: cf.Config.Env, OnBuild: cf.Config.OnBuild}, nil
		}
		compiled, err := dockerfile.ParseWithOptions(strings.NewReader(source), opt)
		if err != nil {
			return compiled, bases, err
		}
		closure := neededStages(compiled, len(compiled.Stages)-1)
		grew := false
		for i, yes := range closure {
			if yes && !needed[i] {
				needed[i], grew = true, true
			}
		}
		if !grew {
			return compiled, bases, nil
		}
	}
	return p, bases, fmt.Errorf("ONBUILD stage dependency discovery did not converge")
}
