package main

import (
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// buildOpts are the engine switches of 'ctrsp build'.
type buildOpts struct {
	NormalizeModes bool // --normalize-modes
	InspectBase    bool // --inspect-base: inspect even a registry base (downloads the layers it needs, D-025)
	NoInspectBase  bool // --no-inspect-base: never read base layers
	Notes          *notes
	ExternalBases  map[int]v1.Image // exact images inspected while compiling the plan
	Target         string           // --target: output stage name; "" = last stage
	// Contexts are the --build-context values, keyed as in dockerfile.Options (D-086).
	Contexts map[string]dockerfile.BuildContext
	Remote   image.RemoteOptions // to open image contexts (platform of the build)
	// Known are the directories created by earlier steps of the CURRENT stage
	// (WORKDIR, parents); set per stage by buildStage, never by the caller.
	Known map[string]bool
	// Unknown is what --unknown-user/--unknown-group make of a --chown name that is not found (D-134).
	Unknown image.ChownFallback
	// Warn receives the warnings of such fallbacks (never silenced by --quiet); nil = stderr not wired (tests).
	Warn io.Writer
	// Base, when set, receives the external image the output stage rests on (D-141).
	Base *BaseInfo
}

// notes prints informational lines to stderr, each kind once per build.
type notes struct {
	w     io.Writer
	quiet bool
	done  map[string]bool
}

func (n *notes) once(key, msg string) {
	if n == nil || n.quiet || n.w == nil || n.done[key] {
		return
	}
	if n.done == nil {
		n.done = map[string]bool{}
	}
	n.done[key] = true
	fmt.Fprintln(n.w, "ctrsp: note: "+msg)
}

// appendOpts are the AppendFiles options of one COPY/ADD layer: inspection per
// the stage's policy, plus the targeted automatic inspection of D-036 when the
// base is a registry image that is otherwise not inspected.
func (bo buildOpts) appendOpts(comment string, inspect bool) image.AppendOptions {
	o := image.AppendOptions{Epoch: image.DefaultEpoch(), Comment: comment, NormalizeModes: bo.NormalizeModes, InspectBase: inspect, KnownDirs: bo.Known}
	o.AutoInspect, o.NoteOnly, o.OnAutoInspect = bo.autoInspect(inspect)
	return o
}

// linkLayer reports whether a COPY/ADD layer is built as BuildKit builds a
// --link layer: on an empty base, so every directory it creates is in the
// layer and replaces the base one. With --chmod, Docker's result is that of a
// plain COPY. Measured on docker buildx 0.30.1 (2026-12-07/08) for COPY from
// the context, a directory context, a stage, heredocs and ADD.
func linkLayer(op dockerfile.FileOp) bool { return op.Link && op.Chmod == "" }

func (bo buildOpts) fromOpts(comment string, inspect bool) image.FromOptions {
	o := image.FromOptions{Epoch: image.DefaultEpoch(), Comment: comment, InspectBase: inspect, KnownDirs: bo.Known}
	o.AutoInspect, o.NoteOnly, o.OnAutoInspect = bo.autoInspect(inspect)
	return o
}

// autoInspect is what is left of the D-036 policy now that inspection is the
// default (D-048): an inspected stage needs nothing extra; with
// --no-inspect-base a step that would create directories with an owner/mode
// only says what is lost. The engine's targeted AutoInspect stays available to
// library callers but 'ctrsp build' no longer needs it.
func (bo buildOpts) autoInspect(inspect bool) (auto, noteOnly bool, note func()) {
	if inspect {
		return false, false, nil
	}
	return false, true, func() { bo.Notes.once("autoinspect-lost", lostDirsNote) }
}

const lostDirsNote = "--no-inspect-base: COPY/ADD with --chown or --chmod creates directories whose owner/mode Docker sets; without reading the base they are left root:root 0755 (and a destination directory may overwrite one that exists in the base): drop --no-inspect-base for exact directory handling."

// inspectFor decides whether a stage reads its base layers. Since D-048 the
// default output must be Docker-identical, so every base is inspected
// (registry bases included: the layers the answer needs are downloaded, at
// most once per build, D-034) unless --no-inspect-base opts out.
// --inspect-base is kept as an explicit spelling of the default.
func (bo buildOpts) inspectFor() bool {
	return !bo.NoInspectBase
}

const registryNote = "--no-inspect-base: base %q comes from a registry and is not inspected (no layer download): WORKDIR and missing parent directories of destinations get no directory entry in the image (Docker creates them), so the image is NOT Docker-identical. Drop the flag for exact Docker layers, or use --quiet to hide this note."

const inspectNote = "base %q comes from a registry: the base layers needed to check destinations and directory entries are read from the local layer index when it has them, otherwise downloaded once for this build (Docker-identical output, D-048). --no-inspect-base skips the inspection and gives up exact directory entries; --quiet hides this note."

// noteRegistry says once per build what happens with a registry base. When the
// stage is inspected (the default), every COPY/ADD destination and WORKDIR is
// checked against the base, which downloads base layers: say so, unless
// --inspect-base asked for it. With --no-inspect-base, say what is given up when
// the step has parent directories (nested).
func (bo buildOpts) noteRegistry(inspect bool, base string, nested bool) {
	switch {
	case inspect && !bo.InspectBase:
		bo.Notes.once("registry-inspect", fmt.Sprintf(inspectNote, base))
	case !inspect && nested:
		bo.Notes.once("registry", fmt.Sprintf(registryNote, base))
	}
}

// buildImage executes a Plan with internal/image: every stage the output
// stage needs is built in order (stages.go). Each stage wires COPY from the
// build context or from an earlier stage, plus the metadata instructions;
// every other construct fails loudly instead of being skipped.
func buildImage(plan *dockerfile.Plan, ctxDir string, ig *dockerfile.Ignore, ropt image.RemoteOptions, bo buildOpts) (v1.Image, error) {
	return buildStages(plan, ctxDir, ig, ropt, bo, bo.Target)
}

// buildStage builds one stage on top of its base: an external image, scratch,
// or the finished image of an earlier stage (sc).
func buildStage(plan *dockerfile.Plan, st dockerfile.Stage, ctxDir string, ig *dockerfile.Ignore, ropt image.RemoteOptions, bo buildOpts, sc *stageSet) (out v1.Image, err error) {
	if st.Platform != "" {
		ropt.Platform = st.Platform
	}
	img, err := sc.openBase(st, ropt, bo)
	defer func() { // on failure free temp layers built so far
		if err != nil && img != nil {
			_ = image.Release(img)
		}
	}()
	if err != nil {
		return nil, fmt.Errorf("open base %q: %w", st.Base, err)
	}
	baseConfig, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read base configuration: %w", err)
	}
	if len(baseConfig.Config.OnBuild) > 0 && !st.OnbuildResolved {
		return nil, fmt.Errorf("base contains inherited ONBUILD triggers: build requires metadata-aware parsing before assembly")
	}
	baseConfig = baseConfig.DeepCopy()
	baseConfig.Config.OnBuild = nil // inherited triggers have been compiled or explicitly skipped
	img, err = mutate.ConfigFile(img, baseConfig)
	if err != nil {
		return nil, err
	}
	remote := !st.Scratch && ((st.BaseStage >= 0 && sc.remote[st.BaseStage]) || (st.BaseStage < 0 && image.IsRegistryRef(st.Base)))
	sc.remote[st.Index] = remote
	known := map[string]bool{}
	if st.BaseStage >= 0 {
		for k := range sc.known[st.BaseStage] {
			known[k] = true
		}
	}
	sc.known[st.Index] = known
	bo.Known = known
	inspect := bo.inspectFor()
	baseLayers := 0
	if ls, lerr := img.Layers(); lerr == nil {
		baseLayers = len(ls)
	}
	var cc image.ConfigChange
	workdir, shellForm, err := sc.inherited(st, img)
	if err != nil {
		return nil, err
	}
	hasCmd := false
	hasEntrypoint := false
	envIdx := map[string]int{}
	keepHistory := len(baseConfig.History)
	epoch := time.Unix(image.DefaultEpoch(), 0).UTC()
	var history []v1.History
	for si, step := range st.Steps {
		at := fmt.Sprintf("line %d", step.Position().Line)
		layersBefore := numLayers(img)
		workdirChecked := true
		switch s := step.(type) {
		case dockerfile.ArgStep:
		case dockerfile.OnbuildStep:
			cc.OnBuild = append(cc.OnBuild, s.Trigger)
		case dockerfile.EnvStep:
			for _, kv := range s.Vars {
				e := kv.Key + "=" + kv.Value
				if i, ok := envIdx[kv.Key]; ok {
					cc.Env[i] = e
				} else {
					envIdx[kv.Key] = len(cc.Env)
					cc.Env = append(cc.Env, e)
				}
			}
		case dockerfile.LabelStep:
			if cc.Labels == nil {
				cc.Labels = map[string]string{}
			}
			for _, kv := range s.Labels {
				cc.Labels[kv.Key] = kv.Value
			}
		case dockerfile.UserStep:
			cc.User = s.User
		case dockerfile.WorkdirStep:
			if path.IsAbs(s.Path) {
				workdir = path.Clean(s.Path)
			} else {
				workdir = path.Join(workdir, s.Path)
			}
			cc.Workdir = workdir
			if workdir != "/" { // the directory exists from here on (created by this step, or by the base)
				for p := strings.TrimPrefix(workdir, "/"); p != "." && p != ""; p = path.Dir(p) {
					known[p] = true
				}
			}
			if workdir != "/" && remote {
				bo.noteRegistry(inspect, st.Base, true)
			}
			workdirChecked = workdir == "/" || inspect || noLayers(img)
			if workdir != "/" && (inspect || noLayers(img)) {
				// Docker creates the WORKDIR directory (root:root 0755, parents too) unless it exists.
				if img, err = image.AppendFiles(img, []image.FileSpec{{Mkdir: true, Dest: workdir}},
					image.AppendOptions{Epoch: image.DefaultEpoch(), Comment: "WORKDIR " + workdir, InspectBase: true}); err != nil {
					return nil, fmt.Errorf("%s: %s: WORKDIR %s: %w", plan.File, at, workdir, err)
				}
			}
		case dockerfile.ExposeStep:
			cc.ExposedPorts = append(cc.ExposedPorts, s.Ports...)
		case dockerfile.VolumeStep:
			cc.Volumes = append(cc.Volumes, s.Paths...)
		case dockerfile.StopSignalStep:
			cc.StopSignal = s.Signal
		case dockerfile.MaintainerStep:
			cc.Author = s.Name // Docker sets the config "author"; no label
		case dockerfile.ShellStep:
			cc.Shell, shellForm = s.Shell, s.Shell
		case dockerfile.EntrypointStep:
			cc.Entrypoint = wrap(s.Cmd, s.Shell, shellForm)
			cc.ClearEntrypoint = len(s.Cmd) == 0
			hasEntrypoint = true
		case dockerfile.CmdStep:
			cc.Cmd = wrap(s.Cmd, s.Shell, shellForm)
			cc.ClearCmd = len(s.Cmd) == 0
			hasCmd = true
		case dockerfile.HealthcheckStep:
			if s.StartInterval != 0 {
				return nil, fmt.Errorf("%s: %s: HEALTHCHECK --start-interval cannot be stored in the image config yet", plan.File, at)
			}
			cc.Healthcheck = &v1.HealthConfig{Test: s.Test, Interval: s.Interval, Timeout: s.Timeout,
				StartPeriod: s.StartPeriod, Retries: s.Retries}
		case dockerfile.CopyStep:
			if s.Chown, err = chownIDs(img, s.Chown, baseLayers, bo, plan.File+": "+at); err != nil {
				return nil, fmt.Errorf("%s: %s: COPY %w", plan.File, at, err)
			}
			if remote {
				bo.noteRegistry(inspect, st.Base, path.Dir(copyDest(s.Dest, workdir)) != "/")
			}
			var next v1.Image
			if dir := bo.Contexts[s.FromContext].Dir; s.FromContext != "" && dir != "" {
				// COPY --from=<directory context>: a COPY from that directory, with its own .dockerignore
				next, err = copyFromDir(img, s, dir, workdir, bo, inspect)
			} else if s.From != "" {
				next, err = sc.copyFrom(img, s, workdir, bo, inspect)
			} else if len(s.Inline) > 0 {
				next, err = heredocCopyStep(img, s, workdir, bo, inspect)
			} else {
				var spec []image.FileSpec
				if len(s.Exclude) > 0 {
					spec, err = copySpecsExclude(s, ctxDir, workdir, ig)
				} else {
					spec, err = copySpecs(s, ctxDir, workdir, ig)
				}
				if err == nil {
					o := bo.appendOpts(s.Text(), inspect)
					o.Link = linkLayer(s.FileOp)
					next, err = image.AppendFiles(img, spec, o)
				}
			}
			if err == nil {
				img = next
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", plan.File, at, err)
			}
		case dockerfile.AddStep:
			if s.Chown, err = chownIDs(img, s.Chown, baseLayers, bo, plan.File+": "+at); err != nil {
				return nil, fmt.Errorf("%s: %s: ADD %w", plan.File, at, err)
			}
			if remote {
				bo.noteRegistry(inspect, st.Base, path.Dir(copyDest(s.Dest, workdir)) != "/")
			}
			next, aerr := addStep(img, s, ctxDir, workdir, ig, bo, inspect)
			if aerr != nil {
				return nil, fmt.Errorf("%s: %s: %w", plan.File, at, aerr)
			}
			img = next
		default:
			return nil, fmt.Errorf("%s: %s: %s is not wired into 'ctrsp build' yet", plan.File, at, step.Kind())
		}
		h, ok, herr := stepHistory(step, img, layersBefore, workdir, shellForm, workdirChecked, si < st.OnbuildSteps, epoch)
		if herr != nil {
			return nil, fmt.Errorf("%s: %s: %w", plan.File, at, herr)
		}
		if ok {
			history = append(history, h)
		}
	}
	if hasEntrypoint && !hasCmd {
		cc.ClearCmd = true
	}
	if img, err = image.Mutate(img, cc); err != nil {
		return nil, err
	}
	return image.SetHistory(img, keepHistory, baseLayers, history, epoch)
}

func numLayers(img v1.Image) int {
	ls, err := img.Layers()
	if err != nil {
		return -1
	}
	return len(ls)
}

// stepHistory is the history entry of one step (D-141): Docker's text; an
// entry with a layer when the step added one, else empty_layer with the
// reason in the comment.
func stepHistory(step dockerfile.Step, img v1.Image, before int, workdir string, shell []string, workdirChecked, fromOnbuild bool, epoch time.Time) (v1.History, bool, error) {
	text, ok := stepHistoryText(step, workdir, shell)
	if !ok {
		return v1.History{}, false, nil
	}
	h := v1.History{Created: v1.Time{Time: epoch}, CreatedBy: text, Comment: historyTool(), EmptyLayer: true}
	ls, err := img.Layers()
	if err != nil {
		return h, false, err
	}
	switch added := len(ls) - before; {
	case added == 1:
		h.EmptyLayer, h.Comment = false, layerComment(ls[len(ls)-1])
	case added > 1:
		return h, false, fmt.Errorf("history: one step added %d layers", added)
	default:
		switch step.(type) {
		case dockerfile.WorkdirStep:
			if workdirChecked {
				h.Comment += ": directory exists, no layer"
			} else {
				h.Comment += ": directory not checked (--no-inspect-base), no layer"
			}
		case dockerfile.CopyStep, dockerfile.AddStep:
			h.Comment += ": nothing new, no layer"
		case dockerfile.OnbuildStep:
			h.Comment += ": trigger stored, runs in images built on this one"
		}
	}
	if fromOnbuild {
		if h.Comment == historyTool() {
			h.Comment += ": from ONBUILD of the base"
		} else {
			h.Comment += "; from ONBUILD of the base"
		}
	}
	return h, true, nil
}

// chownIDs replaces user and group names in a --chown value by numbers read
// from /etc/passwd and /etc/group of the image being built (D-134). A purely
// numeric value is returned unchanged and reads nothing. With --no-inspect-base
// a name is an error unless the stage's base has no layers: the files would
// have to be read from the base.
func chownIDs(img v1.Image, spec string, baseLayers int, bo buildOpts, where string) (string, error) {
	if spec == "" {
		return spec, nil
	}
	u, g, _ := strings.Cut(spec, ":")
	if (u == "" || image.IsDigits(u)) && (g == "" || image.IsDigits(g)) {
		return spec, nil
	}
	uid, gid, warns, err := image.ResolveChown(spec, func() (image.UserFiles, error) {
		if bo.NoInspectBase && baseLayers > 0 {
			return image.UserFiles{}, fmt.Errorf("--chown=%q: a user or group name is looked up in /etc/passwd and /etc/group of the base image, which --no-inspect-base does not read; use numeric ids or drop --no-inspect-base", spec)
		}
		return image.ReadUserFiles(img)
	}, bo.Unknown)
	if err != nil {
		return "", err
	}
	for _, w := range warns {
		if bo.Warn != nil {
			fmt.Fprintf(bo.Warn, "%s: warning: %s\n", where, w)
		}
	}
	return strconv.Itoa(uid) + ":" + strconv.Itoa(gid), nil
}

func wrap(cmd []string, shellFormCmd bool, sh []string) []string {
	if !shellFormCmd {
		return cmd
	}
	if len(sh) == 0 {
		sh = []string{"/bin/sh", "-c"}
	}
	return append(append([]string{}, sh...), strings.Join(cmd, " "))
}

func noLayers(img v1.Image) bool {
	ls, err := img.Layers()
	return err == nil && len(ls) == 0
}

// copyDest is the absolute destination path of a COPY (trailing slash kept as a directory marker).
func copyDest(dest, workdir string) string {
	d := dest
	if !path.IsAbs(d) {
		d = path.Join(workdir, d)
	}
	if strings.HasSuffix(dest, "/") {
		d = path.Join(d, "x") // a directory destination: its parent is the directory itself
	}
	return d
}

// copyFromDir runs COPY --from=<name> for a --build-context that is a local
// directory (D-086): the same as a COPY from the build context, with dir as
// the root and dir's own .dockerignore, as BuildKit does (probe E3).
func copyFromDir(img v1.Image, s dockerfile.CopyStep, dir, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	if s.Parents {
		return nil, fmt.Errorf("COPY --parents with --from=<context> is not wired into 'ctrsp build' yet")
	}
	ig, _, err := dockerfile.LoadIgnore(dir, "")
	if err != nil {
		return nil, err
	}
	s.From, s.FromContext = "", ""
	// sources are paths in the context directory, absolute or relative to its
	// root, as for COPY --from=<stage> ("COPY --from=ctx / /dst", probe E3);
	// cleaning under "/" first keeps ".." from leaving the directory
	srcs := make([]string, len(s.Sources))
	for i, src := range s.Sources {
		r := strings.TrimPrefix(path.Clean("/"+src), "/")
		if r == "" {
			r = "."
		}
		if strings.HasSuffix(src, "/") && r != "." {
			r += "/"
		}
		srcs[i] = r
	}
	s.Sources = srcs
	var spec []image.FileSpec
	if len(s.Exclude) > 0 {
		spec, err = copySpecsExclude(s, dir, workdir, ig)
	} else {
		spec, err = copySpecs(s, dir, workdir, ig)
	}
	if err != nil {
		return nil, err
	}
	o := bo.appendOpts(s.Text(), inspect)
	o.Link = linkLayer(s.FileOp)
	return image.AppendFiles(img, spec, o)
}
