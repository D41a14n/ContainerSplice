package dockerfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
)

// Options tune Parse. The zero value is valid.
type Options struct {
	// File is the name shown in error messages (default "Dockerfile").
	File string
	// BuildArgs are --build-arg values. They override ARG defaults and are
	// only consumed by ARGs that are declared in the file.
	BuildArgs map[string]string
	// Platform is the build and target platform, "os/arch[/variant]", used
	// for the predefined BUILDPLATFORM/TARGETPLATFORM... ARGs (default linux/amd64).
	Platform string
	// Strict requires every external FROM image to be pinned by digest.
	Strict bool
	// AllowPlanned lets features listed as "Planned" in docs/language.md
	// through the parser (ADD URL/git, COPY --from=<image>, ...). The engine
	// must then be able to execute them.
	AllowPlanned bool
	// AllowOnbuildRun stores "ONBUILD RUN ..." triggers as metadata instead of
	// rejecting them. Off by default: such an image runs code in downstream builds.
	AllowOnbuildRun bool
	// ResolveBase supplies external image configuration before stage expansion.
	// Nil keeps parsing offline; callers must resolve inherited triggers before building.
	ResolveBase func(Stage) (BaseMetadata, error)
	// BuildContexts are the named contexts of --build-context (D-086), keyed by
	// ContextKey(name). A FROM base or a COPY --from value whose key matches
	// one is replaced by it, before stage names are looked at (as BuildKit:
	// a named context replaces a stage of the same name).
	BuildContexts map[string]BuildContext
	// ContextKey normalises a name for that lookup (the engine passes image
	// reference normalisation, so "alpine" matches "docker.io/library/alpine:latest").
	// Nil means the lower-cased name.
	ContextKey func(string) string
	// ResolveScratchEnv supplies per-stage platform defaults from the engine without
	// coupling this parser to a particular image library or fetching a base.
	ResolveScratchEnv func(Stage) ([]string, error)
	// IgnoreOnbuild skips all inherited triggers, with warnings.
	IgnoreOnbuild bool
	// IgnoreOnbuildWithoutEnv applies inherited ENV triggers and warns for all others.
	IgnoreOnbuildWithoutEnv bool
}

// Parse reads a Dockerfile and returns its Plan using default Options.
func Parse(r io.Reader) (*Plan, error) { return ParseWithOptions(r, Options{}) }

// ParseWithOptions is Parse with Options. On failure the error is an
// ErrorList of *ClassifiedError (use errors.As to inspect); the returned Plan is
// then partial and non-nil, kept so callers can still show its Warnings.
func ParseWithOptions(r io.Reader, opt Options) (*Plan, error) {
	src, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if opt.File == "" {
		opt.File = "Dockerfile"
	}
	s := &state{
		opt:   opt,
		lines: strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n"),
		plan:  &Plan{File: opt.File, Escape: '\\'},
		meta:  map[string]string{},
		used:  map[string]bool{},
	}
	s.plan.meta = s.meta
	if opt.IgnoreOnbuild && opt.IgnoreOnbuildWithoutEnv {
		s.addErr(ClassPolicy, 0, 0, "--ignore-onbuild and --ignore-onbuild-without-env are mutually exclusive", "choose at most one inherited trigger policy")
		return s.plan, s.errs
	}
	s.directives()

	res, perr := parser.Parse(bytes.NewReader(src))
	if perr != nil {
		line := locLine(perr)
		if line == 0 {
			line = s.directiveErrLine()
		}
		s.addErr(ClassSyntax, line, 0, cleanMsg(perr), "")
		return s.plan, s.errs
	}
	s.plan.Escape = res.EscapeToken
	s.lex = shell.NewLex(res.EscapeToken)
	s.platformVars()

	s.allStages = map[string]bool{} // every AS name, for COPY --from=<later stage> (an error, as BuildKit)
	for _, n := range res.AST.Children {
		if strings.EqualFold(n.Value, "from") {
			var toks []string
			for a := n.Next; a != nil; a = a.Next {
				toks = append(toks, a.Value)
			}
			if k := len(toks); k >= 3 && strings.EqualFold(toks[k-2], "as") {
				s.allStages[strings.ToLower(toks[k-1])] = true
			}
		}
	}
	for _, n := range res.AST.Children {
		s.node(n)
	}
	if len(s.plan.Stages) == 0 && len(s.errs) == 0 {
		s.addErr(ClassSemantic, 0, 0, "no FROM instruction: a Dockerfile needs at least one stage", "start the file with FROM <image>@sha256:<digest>")
	}
	for k := range opt.BuildArgs {
		if !s.used[k] {
			s.plan.UnusedArgs = append(s.plan.UnusedArgs, k)
		}
	}
	sort.Strings(s.plan.UnusedArgs)
	if len(s.errs) > 0 {
		return s.plan, s.errs
	}
	return s.plan, nil
}

type state struct {
	opt   Options
	lines []string
	plan  *Plan
	errs  ErrorList
	lex   *shell.Lex

	meta       map[string]string // global ARG values usable in FROM
	predefined map[string]string
	used       map[string]bool // build-args consumed

	cur       *Stage
	allStages map[string]bool    // lower-cased AS names of the whole file
	args      map[string]*string // ARGs declared in the current stage (nil = declared, undefined)
	env       map[string]string  // ENV of the current stage
	stageEn   []map[string]string
	pos       Pos
}

var directiveRe = regexp.MustCompile(`^#\s*([a-zA-Z][a-zA-Z0-9_-]*)\s*=\s*(.*?)\s*$`)

// directives records "# syntax=" (the only one with meaning for us besides
// "# escape=", which BuildKit's parser applies itself).
func (s *state) directives() {
	for i, l := range s.lines {
		m := directiveRe.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			return
		}
		switch strings.ToLower(m[1]) {
		case "syntax":
			s.plan.Syntax = m[2]
			s.plan.Warnings = append(s.plan.Warnings, Warning{Pos{i + 1, i + 1, 1},
				"# syntax= directive recorded but not followed: ContainerSplice always uses its own Dockerfile parser"})
		case "escape", "check":
		default:
			return
		}
	}
}

func (s *state) platformVars() {
	plat := s.opt.Platform
	if plat == "" {
		plat = "linux/amd64"
	}
	parts := strings.Split(plat, "/")
	get := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	s.predefined = map[string]string{
		"BUILDPLATFORM": plat, "BUILDOS": get(0), "BUILDARCH": get(1), "BUILDVARIANT": get(2),
		"TARGETPLATFORM": plat, "TARGETOS": get(0), "TARGETARCH": get(1), "TARGETVARIANT": get(2),
	}
}

func (s *state) col(line int) int {
	if line < 1 || line > len(s.lines) {
		return 0
	}
	l := s.lines[line-1]
	return len(l) - len(strings.TrimLeft(l, " \t")) + 1
}

func (s *state) src(line int) string {
	if line < 1 || line > len(s.lines) {
		return ""
	}
	return strings.TrimSpace(s.lines[line-1])
}

func (s *state) addErr(c Class, line, col int, msg, hint string) {
	if col == 0 {
		col = s.col(line)
	}
	s.errs = append(s.errs, &ClassifiedError{Class: c, File: s.opt.File, Line: line, Col: col, Msg: msg, Hint: hint, Src: s.src(line)})
}

func (s *state) warn(msg string) {
	s.plan.Warnings = append(s.plan.Warnings, Warning{Pos: s.pos, Msg: msg})
}

// directiveErrLine gives a position to parser errors that BuildKit reports without one: a bad
// "# escape=" directive (the line of the first directive) and an empty file (line 1).
func (s *state) directiveErrLine() int {
	for i, l := range s.lines {
		if m := directiveRe.FindStringSubmatch(strings.TrimSpace(l)); m == nil {
			break
		} else if strings.EqualFold(m[1], "escape") {
			return i + 1
		}
	}
	return 1
}

func locLine(err error) int {
	var le *parser.LocationError
	if errors.As(err, &le) && len(le.Locations) > 0 && len(le.Locations[0]) > 0 {
		return le.Locations[0][0].Start.Line
	}
	return 0
}

func cleanMsg(err error) string {
	m := err.Error()
	m = strings.TrimPrefix(m, "dockerfile parse error: ")
	if i := strings.Index(m, ": "); strings.HasPrefix(m, "dockerfile parse error on line ") && i > 0 {
		m = m[i+2:]
	}
	return m
}

// node handles one top-level AST node.
func (s *state) node(n *parser.Node) {
	line := n.StartLine
	s.pos = Pos{Line: line, EndLine: n.EndLine, Col: s.col(line)}
	name := strings.ToLower(n.Value)
	if name == "run" {
		mount := false
		for _, f := range n.Flags {
			if strings.HasPrefix(strings.ToLower(f), "--mount") {
				mount = true
			}
		}
		e := runError(s.opt.File, line, s.pos.Col, s.src(line), len(n.Heredocs) > 0, mount)
		s.errs = append(s.errs, e)
		return
	}
	v, err := instructions.ParseInstruction(n)
	if err != nil {
		var ue *instructions.UnknownInstructionError
		if errors.As(err, &ue) {
			s.addErr(ClassRejected, line, 0, fmt.Sprintf("unknown or unsupported instruction %q", n.Value),
				"ContainerSplice accepts only the non-executing Dockerfile instructions; see docs/language.md. "+suggestion(err))
			return
		}
		s.addErr(ClassSyntax, line, 0, cleanMsg(err), "")
		return
	}
	b := func(kind string) base {
		return base{pos: s.pos, text: strings.TrimSpace(n.Original), kind: kind}
	}
	if st, ok := v.(*instructions.Stage); ok {
		s.from(st, b("FROM"))
		return
	}
	if a, ok := v.(*instructions.ArgCommand); ok && s.cur == nil {
		s.arg(a, b("ARG"), true)
		return
	}
	if s.cur == nil {
		s.addErr(ClassSemantic, line, 0, fmt.Sprintf("%s before any FROM", strings.ToUpper(n.Value)), "only ARG may appear before the first FROM")
		return
	}
	s.step(v, b)
}

func suggestion(err error) string {
	m := err.Error()
	if i := strings.Index(m, "did you mean"); i >= 0 {
		return m[i:]
	}
	return ""
}

var knownInstruction = map[string]bool{
	"add": true, "arg": true, "cmd": true, "copy": true, "entrypoint": true, "env": true, "expose": true,
	"healthcheck": true, "label": true, "run": true, "shell": true, "stopsignal": true, "user": true,
	"volume": true, "workdir": true,
}

var digestRe = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

func (s *state) from(st *instructions.Stage, b base) {
	errorsBefore := len(s.errs)
	exp := func(w string) (string, error) { return s.expand(w, s.metaEnv(), false) }
	baseRef, err := exp(st.BaseName)
	if err != nil {
		s.addErr(ClassSyntax, s.pos.Line, 0, err.Error(), "")
	}
	plat, err := exp(st.Platform)
	if err != nil {
		s.addErr(ClassSyntax, s.pos.Line, 0, err.Error(), "")
	}
	stage := Stage{Index: len(s.plan.Stages), Name: st.Name, Base: baseRef, BaseStage: -1, Platform: plat, Pos: s.pos, Source: b.text}
	ctxName, bc, isCtx := s.contextOrStage(baseRef)
	if isCtx {
		stage.Context = ctxName
		for _, p := range s.plan.Stages {
			if p.Name != "" && strings.EqualFold(p.Name, baseRef) {
				stage.ReplacesStage = true
			}
		}
		if bc.Dir != "" {
			stage.ContextDir, stage.Scratch = bc.Dir, true // the directory's files on an empty image
		} else {
			stage.Base = bc.Image
		}
		baseRef = stage.Base
	}

	if baseRef == "" {
		s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("FROM base image is empty after expanding %q", st.BaseName),
			"declare the variable with ARG before the first FROM (ARG IMAGE=...) or pass --build-arg")
	}
	if st.Name != "" {
		for _, p := range s.plan.Stages {
			if p.Name == st.Name {
				s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("duplicate stage name %q (first defined at line %d)", st.Name, p.Pos.Line), "")
			}
		}
	}
	s.env = map[string]string{}
	s.args = map[string]*string{}
	for i, p := range s.plan.Stages {
		if !isCtx && p.Name != "" && strings.EqualFold(p.Name, baseRef) {
			stage.BaseStage = i
			for k, v := range s.stageEn[i] {
				s.env[k] = v
			}
		}
	}
	if stage.BaseStage < 0 {
		switch {
		case stage.ContextDir != "":
		case strings.EqualFold(baseRef, "scratch"):
			stage.Scratch = true
		case baseRef != "" && s.opt.Strict && !digestRe.MatchString(baseRef):
			s.addErr(ClassPolicy, s.pos.Line, 0, fmt.Sprintf("FROM %s is not pinned by digest (strict mode)", baseRef),
				"use FROM <image>@sha256:<64 hex digits> so the build is reproducible")
		}
	}
	s.plan.Stages = append(s.plan.Stages, stage)
	s.stageEn = append(s.stageEn, s.env)
	s.cur = &s.plan.Stages[len(s.plan.Stages)-1]
	if len(s.errs) != errorsBefore {
		return
	}
	s.resolveInherited()
}

func (s *state) metaEnv() envMap {
	e := envMap{}
	for k, v := range s.predefined {
		e[k] = v
	}
	for k, v := range s.meta {
		e[k] = v
	}
	return e
}

// stageEnv is what $VAR sees inside a stage: declared ARGs, overridden by ENV.
func (s *state) stageEnv() envMap {
	e := envMap{}
	for k, v := range s.args {
		if v != nil {
			e[k] = *v
		}
	}
	for k, v := range s.env {
		e[k] = v
	}
	return e
}

func (s *state) arg(a *instructions.ArgCommand, b base, global bool) {
	for _, kv := range a.Args {
		var env envMap
		if global {
			env = s.metaEnv()
		} else {
			env = s.stageEnv()
		}
		name := kv.Key
		var def *string
		if kv.Value != nil {
			d, err := s.expand(*kv.Value, env, !global && s.baseUnread())
			if err != nil {
				s.addErr(ClassSyntax, s.pos.Line, 0, err.Error(), "")
			}
			def = &d
		}
		var val *string
		if bv, ok := s.opt.BuildArgs[name]; ok {
			s.used[name] = true
			val = &bv
		} else if def != nil {
			val = def
		} else if !global {
			if g, ok := s.meta[name]; ok {
				val = &g
			} else if p, ok := s.predefined[name]; ok {
				val = &p
			}
		} else if p, ok := s.predefined[name]; ok {
			val = &p
		}
		step := ArgStep{base: b, Name: name, Default: def, Value: val}
		if global {
			if val != nil {
				s.meta[name] = *val
			}
			s.plan.MetaArgs = append(s.plan.MetaArgs, step)
			continue
		}
		s.args[name] = val
		s.cur.Steps = append(s.cur.Steps, step)
	}
}

func (s *state) step(v any, b func(string) base) {
	exp := func(w string) (string, error) { return s.expand(w, s.stageEnv(), s.baseUnread()) }
	expRaw := func(w string) (string, error) { return s.expandRaw(w, s.stageEnv(), s.baseUnread()) }
	fail := func(err error) {
		if err != nil {
			s.addErr(ClassSyntax, s.pos.Line, 0, err.Error(), "")
		}
	}
	add := func(st Step) { s.cur.Steps = append(s.cur.Steps, st) }

	switch c := v.(type) {
	case *instructions.ArgCommand:
		s.arg(c, b("ARG"), false)
	case *instructions.EnvCommand:
		fail(c.Expand(exp))
		st := EnvStep{base: b("ENV")}
		for _, kv := range c.Env {
			st.Vars = append(st.Vars, KV{kv.Key, kv.Value})
		}
		for _, kv := range st.Vars {
			s.env[kv.Key] = kv.Value
		}
		add(st)
	case *instructions.LabelCommand:
		fail(c.Expand(exp))
		st := LabelStep{base: b("LABEL")}
		for _, kv := range c.Labels {
			st.Labels = append(st.Labels, KV{kv.Key, kv.Value})
		}
		add(st)
	case *instructions.MaintainerCommand:
		s.warn("MAINTAINER is deprecated in Docker; use LABEL org.opencontainers.image.authors")
		add(MaintainerStep{base: b("MAINTAINER"), Name: c.Maintainer})
	case *instructions.WorkdirCommand:
		fail(c.Expand(exp))
		add(WorkdirStep{base: b("WORKDIR"), Path: c.Path})
	case *instructions.UserCommand:
		fail(c.Expand(exp))
		add(UserStep{base: b("USER"), User: c.User})
	case *instructions.StopSignalCommand:
		fail(c.Expand(exp))
		add(StopSignalStep{base: b("STOPSIGNAL"), Signal: c.Signal})
	case *instructions.VolumeCommand:
		fail(c.Expand(exp))
		add(VolumeStep{base: b("VOLUME"), Paths: c.Volumes})
	case *instructions.ExposeCommand:
		st := ExposeStep{base: b("EXPOSE")}
		for _, p := range c.Ports {
			e := s.stageEnv()
			ws, err := s.lex.ProcessWords(p, e)
			fail(err)
			st.Ports = append(st.Ports, ws...)
		}
		add(st)
	case *instructions.EntrypointCommand:
		add(EntrypointStep{base: b("ENTRYPOINT"), Cmd: c.CmdLine, Shell: c.PrependShell})
	case *instructions.CmdCommand:
		add(CmdStep{base: b("CMD"), Cmd: c.CmdLine, Shell: c.PrependShell})
	case *instructions.ShellCommand:
		add(ShellStep{base: b("SHELL"), Shell: c.Shell})
	case *instructions.HealthCheckCommand:
		st := HealthcheckStep{base: b("HEALTHCHECK")}
		if h := c.Health; h != nil {
			st.Test, st.Interval, st.Timeout = h.Test, h.Interval, h.Timeout
			st.StartPeriod, st.StartInterval, st.Retries = h.StartPeriod, h.StartInterval, h.Retries
			st.None = len(h.Test) == 1 && h.Test[0] == "NONE"
		}
		add(st)
	case *instructions.OnbuildCommand:
		if f := strings.Fields(c.Expression); len(f) > 0 && strings.EqualFold(f[0], "RUN") && !s.opt.AllowOnbuildRun {
			s.errs = append(s.errs, &ClassifiedError{Class: ClassRun, File: s.opt.File, Line: s.pos.Line, Col: s.pos.Col, Src: s.src(s.pos.Line),
				Msg:  "ONBUILD RUN is not supported: the image would carry a trigger that executes code in every downstream Docker build that uses it as a base",
				Hint: runHint})
			return
		}
		if f := strings.Fields(c.Expression); len(f) > 0 && !knownInstruction[strings.ToLower(f[0])] {
			s.addErr(ClassRejected, s.pos.Line, 0, fmt.Sprintf("unknown ONBUILD trigger instruction %q", f[0]),
				"the trigger must be a Dockerfile instruction other than FROM, MAINTAINER or ONBUILD; see docs/language.md")
			return
		}
		add(OnbuildStep{base: b("ONBUILD"), Trigger: c.Expression})
	case *instructions.CopyCommand:
		fail(c.Expand(exp))
		fail(c.ExpandRaw(expRaw))
		from, err := exp(c.From)
		fail(err)
		st := CopyStep{base: b("COPY"), FileOp: fileOp(c.SourcesAndDest, c.Chown, c.Chmod, c.Link, c.ExcludePatterns), From: from, FromStage: -1, Parents: c.Parents}
		if name, bc, ok := s.contextOrStage(from); from != "" && ok {
			st.FromContext = name // a named context replaces a stage of the same name, as BuildKit
			if s.opt.Strict && bc.Image != "" && !digestRe.MatchString(bc.Image) {
				s.addErr(ClassPolicy, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s: build context image %s is not pinned by digest (strict mode)", from, bc.Image),
					"give the context as docker-image://<image>@sha256:<64 hex digits>")
			}
		} else if from != "" {
			st.FromStage = s.resolveFrom(from)
			if st.FromStage < 0 && !digitsRe.MatchString(from) {
				st.FromImage = from // an external image (D-090); the engine opens it with the build's platform
			}
		}
		add(st)
	case *instructions.AddCommand:
		fail(c.Expand(exp))
		fail(c.ExpandRaw(expRaw))
		st := AddStep{base: b("ADD"), FileOp: fileOp(c.SourcesAndDest, c.Chown, c.Chmod, c.Link, c.ExcludePatterns), Checksum: c.Checksum, KeepGit: c.KeepGitDir, Unpack: c.Unpack}
		for _, src := range st.Sources {
			if isRemote(src) {
				st.Remote = append(st.Remote, src)
			}
		}
		if !s.opt.AllowPlanned {
			if len(st.Remote) > 0 {
				s.addErr(ClassPlanned, s.pos.Line, 0, fmt.Sprintf("ADD of a remote source (%s) is not supported in v1", st.Remote[0]),
					"ADD from URL/git is planned (it needs network at build time and a --checksum). For now download the file yourself, verify it, and COPY it from the build context")
			}
			if st.Checksum != "" || c.KeepGitDir != nil || c.Unpack != nil {
				s.addErr(ClassPlanned, s.pos.Line, 0, "ADD --checksum/--keep-git-dir/--unpack are not supported in v1 (they apply to remote sources)",
					"see docs/language.md")
			}
		}
		add(st)
	default:
		s.addErr(ClassRejected, s.pos.Line, 0, fmt.Sprintf("instruction %T is not supported", v), "see docs/language.md")
	}
}

func fileOp(sd instructions.SourcesAndDest, chown, chmod string, link bool, excl []string) FileOp {
	op := FileOp{Sources: sd.SourcePaths, Dest: sd.DestPath, Chown: chown, Chmod: chmod, Link: link, Exclude: excl}
	for _, c := range sd.SourceContents {
		op.Inline = append(op.Inline, InlineFile{Name: c.Path, Data: c.Data})
	}
	return op
}

var remoteRe = regexp.MustCompile(`(?i)^(https?://|git://|git@|ssh://)`)

func isRemote(src string) bool {
	return remoteRe.MatchString(src) || (strings.HasSuffix(strings.SplitN(src, "#", 2)[0], ".git") && strings.Contains(src, "://"))
}

var digitsRe = regexp.MustCompile(`^[0-9]+$`)

// contextOrStage resolves a FROM base or COPY --from value as BuildKit does
// (probe T37, D-086): a value that names an earlier stage, in any case, uses
// the context that replaces that stage, if there is one; otherwise only a
// context whose name matches the value as written is used.
func (s *state) contextOrStage(ref string) (string, BuildContext, bool) {
	for _, p := range s.plan.Stages {
		if p.Name != "" && strings.EqualFold(p.Name, ref) {
			if n, bc, ok := s.contextFor(strings.ToLower(p.Name)); ok {
				return n, bc, true
			}
			break
		}
	}
	return s.contextFor(ref)
}

// contextFor returns the --build-context that a FROM base or COPY --from value
// names, and records that it is used. Stage indexes ("COPY --from=0") never
// name a context.
func (s *state) contextFor(ref string) (string, BuildContext, bool) {
	if ref == "" || len(s.opt.BuildContexts) == 0 || digitsRe.MatchString(ref) {
		return "", BuildContext{}, false
	}
	key := strings.ToLower(ref)
	if s.opt.ContextKey != nil {
		key = s.opt.ContextKey(ref)
	}
	bc, ok := s.opt.BuildContexts[key]
	if !ok {
		return "", BuildContext{}, false
	}
	if s.plan.ContextsUsed == nil {
		s.plan.ContextsUsed = map[string]bool{}
	}
	s.plan.ContextsUsed[key] = true
	return key, bc, true
}

// resolveFrom maps COPY --from to a stage index, or -1 for an external image
// (Supported since D-090; -1 with an error for a bad stage index).
func (s *state) resolveFrom(from string) int {
	cur := s.cur.Index
	if digitsRe.MatchString(from) {
		n := 0
		fmt.Sscanf(from, "%d", &n)
		if n < cur {
			return n
		}
		s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s refers to stage %d, which is not defined before this stage", from, n),
			"--from can only refer to an earlier stage (by name or index)")
		return -1
	}
	for i, st := range s.plan.Stages {
		if st.Name != "" && strings.EqualFold(st.Name, from) {
			if i == cur {
				s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s refers to its own stage", from), "")
				return -1
			}
			return i
		}
	}
	if s.allStages[strings.ToLower(from)] { // BuildKit: cannot copy from stage "b", it needs to be defined before current stage
		s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s refers to a stage that is defined after this stage", from),
			"--from can only refer to an earlier stage (by name or index); move the stage up")
		return -1
	}
	repo := strings.SplitN(from, "@", 2)[0]
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	if strings.EqualFold(from, "scratch") {
		s.addErr(ClassSemantic, s.pos.Line, 0, "COPY --from=scratch: scratch is the empty image, there is nothing to copy", "")
		return -1
	}
	if strings.HasPrefix(from, "/") || strings.HasPrefix(from, ".") || strings.Contains(from, "\\") {
		// a local path is no image reference (Docker refuses it); an OCI layout is given with --build-context oci-layout://
		s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s is neither an earlier stage nor an image reference (a local OCI layout needs --build-context NAME=oci-layout://DIR)", from), "")
		return -1
	}
	if strings.ContainsAny(from, " \t") || repo != strings.ToLower(repo) {
		s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s is neither an earlier stage nor a valid image reference (image names are lower case)", from), "")
		return -1
	}
	if s.opt.Strict && !digestRe.MatchString(from) {
		s.addErr(ClassPolicy, s.pos.Line, 0, fmt.Sprintf("COPY --from=%s is not pinned by digest (strict mode)", from),
			"use COPY --from=<image>@sha256:<64 hex digits> so the build is reproducible")
	}
	return -1
}

// expand replaces the variables in w. baseUnread: env lacks the base image's
// variables because the base was not read (see baseUnread).
func (s *state) expand(w string, env envMap, baseUnread bool) (string, error) {
	if w == "" {
		return "", nil
	}
	out, unmatched, err := s.lex.ProcessWord(w, env)
	s.warnUnmatched(unmatched, baseUnread)
	return out, err
}

func (s *state) expandRaw(w string, env envMap, baseUnread bool) (string, error) {
	lex := shell.NewLex(s.plan.Escape)
	lex.SkipProcessQuotes = true
	out, unmatched, err := lex.ProcessWord(w, env)
	s.warnUnmatched(unmatched, baseUnread)
	return out, err
}

// baseUnread reports whether the current stage starts, directly or through
// earlier stages, from an external image whose configuration was not read
// (offline: ctrsp check). Its ENV may define variables the Dockerfile uses.
func (s *state) baseUnread() bool {
	st := s.cur
	for st != nil && st.BaseStage >= 0 {
		st = &s.plan.Stages[st.BaseStage]
	}
	return st != nil && !st.OnbuildResolved
}

func (s *state) warnUnmatched(m map[string]struct{}, baseUnread bool) {
	var names []string
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if baseUnread {
			s.warn(fmt.Sprintf("variable $%s is not defined in this stage; the base image is not read here: if it sets $%s, the build uses that value, otherwise an empty string (then declare it with ARG or ENV)", k, k))
			continue
		}
		s.warn(fmt.Sprintf("variable $%s is not defined; it expands to an empty string (declare it with ARG or ENV)", k))
	}
}

// envMap is a case-sensitive shell.EnvGetter (BuildKit's own normalises case on Windows).
type envMap map[string]string

func (e envMap) Get(k string) (string, bool) { v, ok := e[k]; return v, ok }
func (e envMap) Keys() []string {
	ks := make([]string, 0, len(e))
	for k := range e {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
