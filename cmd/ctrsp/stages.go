package main

import (
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// Multi-stage builds. Each stage is built into a v1.Image in file order; a
// stage can be the base of a later stage (FROM stage) and the source of
// COPY --from=<stage|index>. COPY --from reads the stage's FINAL filesystem
// view (base layers plus added layers, whiteouts and overwrites applied)
// through image.View: no filesystem is ever materialised. See docs/language.md
// and testdata/features/multistage-copy-from.

// stageSet holds the finished stage images of one build.
type stageSet struct {
	plan   *dockerfile.Plan
	imgs   map[int]v1.Image
	views  map[int]*image.View
	remote map[int]bool // stage image rests on a registry base (its layers are not local)
	known  map[int]map[string]bool
	bases  map[int]v1.Image
	// views of --build-context images read by COPY --from (D-086), by key
	ctxViews map[string]*image.View
	// external base of a stage (FROM <image>): reference and manifest digest
	baseOf map[int]BaseInfo
}

// BaseInfo names the external image a build rests on (D-141), for the
// org.opencontainers.image.base.* annotations of the output.
type BaseInfo struct {
	Name   string  // registry reference as written in FROM; "" for an OCI layout
	Digest v1.Hash // manifest digest of the (platform) image used
}

// buildStages builds the stages the output stage depends on and returns the
// output image. target is a stage name; "" means the last stage (Docker's
// default). Stages the output does not need, directly or through FROM stage
// and COPY --from, are skipped, as BuildKit does.
func buildStages(plan *dockerfile.Plan, ctxDir string, ig *dockerfile.Ignore, ropt image.RemoteOptions, bo buildOpts, target string) (out v1.Image, err error) {
	if len(plan.Stages) == 0 {
		return nil, fmt.Errorf("%s: no stage to build", plan.File)
	}
	tgt := len(plan.Stages) - 1
	if target != "" {
		tgt = -1
		for i, st := range plan.Stages {
			if st.Name != "" && strings.EqualFold(st.Name, target) {
				tgt = i
			}
		}
		if tgt < 0 {
			return nil, fmt.Errorf("target stage %q not found (stages are matched by their AS name)", target)
		}
	}
	need := neededStages(plan, tgt)
	sc := &stageSet{plan: plan, imgs: map[int]v1.Image{}, views: map[int]*image.View{}, remote: map[int]bool{}, known: map[int]map[string]bool{}, bases: bo.ExternalBases, baseOf: map[int]BaseInfo{}}
	defer func() {
		keep := out
		if err != nil {
			keep = nil
		}
		all := make([]v1.Image, 0, len(sc.imgs))
		for _, img := range sc.imgs {
			all = append(all, img)
		}
		// earlier stages are only needed while later ones are built; the output
		// image keeps (and the caller releases) the layers it shares with them
		_ = image.ReleaseExcept(keep, all...)
	}()
	for i, st := range plan.Stages {
		if !need[i] {
			continue
		}
		img, err := buildStage(plan, st, ctxDir, ig, ropt, bo, sc)
		if err != nil {
			return nil, fmt.Errorf("stage %s: %w", stageLabel(st), err)
		}
		sc.imgs[i] = img
	}
	if bo.Base != nil { // the external image at the root of the output stage's FROM chain
		*bo.Base = BaseInfo{}
		for i := tgt; i >= 0; i = plan.Stages[i].BaseStage {
			if b, ok := sc.baseOf[i]; ok {
				*bo.Base = b
				break
			}
		}
	}
	return sc.imgs[tgt], nil
}

func stageLabel(st dockerfile.Stage) string {
	if st.Name != "" {
		return fmt.Sprintf("%d (%s)", st.Index, st.Name)
	}
	return strconv.Itoa(st.Index)
}

// neededStages marks tgt and, recursively, every stage used as a base or as a
// COPY --from source.
func neededStages(plan *dockerfile.Plan, tgt int) []bool {
	need := make([]bool, len(plan.Stages))
	var visit func(i int)
	visit = func(i int) {
		if i < 0 || i >= len(need) || need[i] {
			return
		}
		need[i] = true
		st := plan.Stages[i]
		visit(st.BaseStage)
		for _, step := range st.Steps {
			if c, ok := step.(dockerfile.CopyStep); ok {
				visit(c.FromStage)
			}
		}
	}
	visit(tgt)
	return need
}

// openBase returns the starting image of a stage.
func (sc *stageSet) openBase(st dockerfile.Stage, ropt image.RemoteOptions, bo buildOpts) (v1.Image, error) {
	if st.ContextDir != "" {
		// FROM <directory context>: an empty image plus one layer with the
		// directory's files (its .dockerignore applied), as BuildKit (probe E4)
		img, err := image.Open("scratch", ropt)
		if err != nil {
			return nil, err
		}
		if st.ReplacesStage { // BuildKit leaves WorkingDir unset here (probe T34)
			cf, err := img.ConfigFile()
			if err != nil {
				return nil, err
			}
			cf = cf.DeepCopy()
			cf.Config.WorkingDir = ""
			if img, err = mutate.ConfigFile(img, cf); err != nil {
				return nil, err
			}
		}
		ig, _, err := dockerfile.LoadIgnore(st.ContextDir, "")
		if err != nil {
			return nil, err
		}
		cs := dockerfile.CopyStep{FileOp: dockerfile.FileOp{Sources: []string{"."}, Dest: "/"}, FromStage: -1}
		spec, err := copySpecs(cs, st.ContextDir, "/", ig)
		if err != nil {
			return nil, err
		}
		return image.AppendFiles(img, spec, bo.appendOpts("FROM "+st.Context+" (build context)", false))
	}
	if st.BaseStage >= 0 {
		img := sc.imgs[st.BaseStage]
		if img == nil {
			return nil, fmt.Errorf("base stage %d has not been built", st.BaseStage)
		}
		return img, nil
	}
	img := sc.bases[st.Index]
	if img == nil {
		var err error
		if img, err = image.Open(st.Base, ropt); err != nil {
			return nil, err
		}
	}
	if st.Scratch {
		return img, nil
	}
	// The base's own manifest annotations describe the base (its version,
	// revision, source): never carry them into the new image (D-141).
	d, err := img.Digest()
	if err != nil {
		return nil, err
	}
	b := BaseInfo{Digest: d}
	if image.IsRegistryRef(st.Base) {
		b.Name = st.Base
	}
	sc.baseOf[st.Index] = b
	return image.WithoutAnnotations(img), nil
}

// inherited returns the WORKDIR and SHELL a stage starts with. A stage based on
// an earlier stage inherits the whole config of that stage's final image
// (as Docker does), so relative COPY destinations and shell-form commands must
// see its WorkingDir and Shell. Reading config never requires reading layers.
func (sc *stageSet) inherited(st dockerfile.Stage, img v1.Image) (workdir string, shell []string, err error) {
	workdir = "/"
	cf, err := img.ConfigFile()
	if err != nil {
		return "", nil, err
	}
	if cf.Config.WorkingDir != "" {
		workdir = path.Clean(cf.Config.WorkingDir)
	}
	return workdir, append([]string(nil), cf.Config.Shell...), nil
}

func (sc *stageSet) view(i int) (*image.View, error) {
	if v := sc.views[i]; v != nil {
		return v, nil
	}
	img := sc.imgs[i]
	if img == nil {
		return nil, fmt.Errorf("stage %d has not been built", i)
	}
	v, err := image.NewView(img)
	if err != nil {
		return nil, fmt.Errorf("read stage %d: %w", i, err)
	}
	sc.views[i] = v
	return v, nil
}

// copyFrom turns one COPY --from=<stage> step into a layer on top of img.
// Destination, --chown and --chmod follow the same rules as COPY from the build
// context (docs/language.md); sources are paths in the stage's final filesystem
// (absolute or relative to its root), without wildcards.
func (sc *stageSet) copyFrom(img v1.Image, s dockerfile.CopyStep, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	switch {
	// the refusals first, for every source kind: an image or image context must
	// not skip them (review finding on PR #153: --exclude and --parents were ignored)
	case len(s.Inline) > 0:
		return nil, fmt.Errorf("COPY heredoc sources are not wired into 'ctrsp build' yet")
	case s.Parents || len(s.Exclude) > 0:
		return nil, fmt.Errorf("COPY --from with --parents/--exclude is not wired into 'ctrsp build' yet")
	case s.FromContext != "", s.FromImage != "":
	case s.FromStage < 0:
		return nil, fmt.Errorf("COPY --from=%s: only earlier stages can be copied from", s.From)
	}
	opts := bo.fromOpts(s.Text(), inspect)
	opts.Link = linkLayer(s.FileOp)
	if s.Chmod != "" {
		m, err := strconv.ParseUint(s.Chmod, 8, 32)
		if err != nil {
			return nil, fmt.Errorf("COPY --chmod=%q: only octal modes are supported", s.Chmod)
		}
		if m > 0o777 {
			return nil, fmt.Errorf("COPY --chmod=%q: setuid/setgid/sticky bits are not wired into 'ctrsp build' yet", s.Chmod)
		}
		if m == 0 {
			return nil, fmt.Errorf("COPY --chmod=%q: mode 000 cannot be represented by the engine yet", s.Chmod)
		}
		opts.Mode = fs.FileMode(m)
	}
	if s.Chown != "" {
		u, g, _ := strings.Cut(s.Chown, ":")
		if g == "" {
			g = u
		}
		uid, e1 := strconv.Atoi(u)
		gid, e2 := strconv.Atoi(g)
		if e1 != nil || e2 != nil || uid < 0 || gid < 0 {
			return nil, fmt.Errorf("COPY --chown=%q: expected numeric uid[:gid] after name lookup (internal error)", s.Chown)
		}
		opts.Owner = &[2]int{uid, gid}
	}
	rawDest := s.Dest
	destIsDir := strings.HasSuffix(rawDest, "/") || rawDest == "." || rawDest == ".." ||
		strings.HasSuffix(rawDest, "/.") || strings.HasSuffix(rawDest, "/..")
	dest := rawDest
	if !path.IsAbs(dest) {
		dest = path.Join(workdir, dest)
	}
	dest = path.Clean(dest)
	if len(s.Sources) > 1 && !destIsDir {
		return nil, fmt.Errorf("COPY with several sources needs a destination ending in / (got %q)", rawDest)
	}
	specs := make([]image.FromSpec, 0, len(s.Sources))
	for _, src := range s.Sources {
		if strings.ContainsAny(src, "*?[") {
			return nil, fmt.Errorf("COPY wildcard source %q is not wired into 'ctrsp build' yet", src)
		}
		specs = append(specs, image.FromSpec{Src: src, Dest: dest, IntoDir: destIsDir})
	}
	var v *image.View
	var err error
	if s.FromContext != "" {
		v, err = sc.contextView(s.FromContext, bo)
	} else if s.FromImage != "" {
		v, err = sc.imageView(s.FromImage, bo)
	} else {
		v, err = sc.view(s.FromStage)
	}
	if err != nil {
		return nil, err
	}
	return image.AppendFrom(img, v, specs, opts)
}

// contextView opens the image of an image --build-context (D-086) once per
// build and returns its merged filesystem view, as for a stage.
func (sc *stageSet) contextView(key string, bo buildOpts) (*image.View, error) {
	bc := bo.Contexts[key]
	if bc.Image == "" {
		return nil, fmt.Errorf("build context %q is not an image", key)
	}
	v, err := sc.openView("context:"+key, bc.Image, bo)
	if err != nil {
		return nil, fmt.Errorf("build context %q: %w", key, err)
	}
	return v, nil
}

// imageView is the merged filesystem view of COPY --from=<image> (D-090),
// opened once per build with the build's platform, as BuildKit does.
func (sc *stageSet) imageView(ref string, bo buildOpts) (*image.View, error) {
	v, err := sc.openView("image:"+ref, ref, bo)
	if err != nil {
		return nil, fmt.Errorf("COPY --from=%s: %w", ref, err)
	}
	return v, nil
}

func (sc *stageSet) openView(key, ref string, bo buildOpts) (*image.View, error) {
	if v := sc.ctxViews[key]; v != nil {
		return v, nil
	}
	img, err := image.Open(ref, bo.Remote)
	if err != nil {
		return nil, err
	}
	v, err := image.NewView(img)
	if err != nil {
		return nil, err
	}
	if sc.ctxViews == nil {
		sc.ctxViews = map[string]*image.View{}
	}
	sc.ctxViews[key] = v
	return v, nil
}
