package dockerfile

import (
	"fmt"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
)

// resolveInherited runs at FROM, before the child stage's instructions are expanded.
// Triggers become ordinary steps; only newly authored ONBUILD steps propagate.
func (s *state) resolveInherited() {
	var inherited []string
	switch {
	case s.cur.BaseStage >= 0:
		s.cur.OnbuildResolved = true
		for _, step := range s.plan.Stages[s.cur.BaseStage].Steps {
			if trigger, ok := step.(OnbuildStep); ok {
				inherited = append(inherited, trigger.Trigger)
			}
		}
	case s.cur.Scratch:
		s.cur.OnbuildResolved = true
		var defaults []string
		if s.opt.ResolveScratchEnv != nil {
			var err error
			defaults, err = s.opt.ResolveScratchEnv(*s.cur)
			if err != nil {
				s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("resolve scratch configuration: %v", err), "")
				return
			}
		}
		for _, entry := range defaults {
			key, value, ok := strings.Cut(entry, "=")
			if !ok || key == "" {
				s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("invalid scratch environment entry %q", entry), "")
				return
			}
			s.env[key] = value
		}
	case s.opt.ResolveBase != nil:
		metadata, err := s.opt.ResolveBase(*s.cur)
		if err != nil {
			s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("resolve base %q configuration: %v", s.cur.Base, err), "")
			return
		}
		s.cur.OnbuildResolved = true
		for _, entry := range metadata.Env {
			key, value, ok := strings.Cut(entry, "=")
			if !ok || key == "" {
				s.addErr(ClassSemantic, s.pos.Line, 0, fmt.Sprintf("base %q has invalid environment entry %q", s.cur.Base, entry), "")
				return
			}
			s.env[key] = value
		}
		inherited = metadata.OnBuild
	default:
		return
	}
	s.cur.InheritedOnBuild = append([]string(nil), inherited...)
	position := s.pos
	var selected []*parser.Node
	errorsBefore := len(s.errs)
	for _, raw := range inherited {
		words := strings.Fields(raw)
		isEnv := len(words) > 0 && strings.EqualFold(words[0], "ENV")
		if s.opt.IgnoreOnbuild || (s.opt.IgnoreOnbuildWithoutEnv && !isEnv) {
			s.warn(fmt.Sprintf("ignoring inherited ONBUILD trigger from base %q: %s; skipping it may change the image's intended behavior", s.cur.Base, raw))
			continue
		}
		if len(words) > 0 && strings.EqualFold(words[0], "RUN") {
			s.addErr(ClassRun, position.Line, 0, fmt.Sprintf("inherited ONBUILD RUN from base %q is not supported: %s", s.cur.Base, raw), "use --onbuild=ignore to skip all inherited triggers or --onbuild=env to keep only ENV; skipped triggers change build semantics")
			continue
		}
		// A trigger is one instruction, not a second Dockerfile with directives.
		badDirective := false
		for _, line := range strings.Split(raw, "\n") {
			if directiveRe.MatchString(strings.TrimSpace(line)) {
				badDirective = true
			}
		}
		parsed, err := parser.Parse(strings.NewReader("# escape=" + string(s.plan.Escape) + "\n" + raw + "\n"))
		if err != nil || badDirective || len(parsed.AST.Children) != 1 {
			msg := "expected exactly one instruction without parser directives"
			if err != nil {
				msg = cleanMsg(err)
			}
			s.addErr(ClassSyntax, position.Line, 0, fmt.Sprintf("invalid inherited ONBUILD trigger from base %q (%q): %s", s.cur.Base, raw, msg), "")
			continue
		}
		node := parsed.AST.Children[0]
		name := strings.ToLower(node.Value)
		if !knownInstruction[name] || name == "run" {
			s.addErr(ClassRejected, position.Line, 0, fmt.Sprintf("inherited ONBUILD trigger %q from base %q is not permitted", raw, s.cur.Base), "FROM, MAINTAINER and nested ONBUILD are not allowed in triggers")
			continue
		}
		if _, err := instructions.ParseInstruction(node); err != nil {
			s.addErr(ClassSyntax, position.Line, 0, fmt.Sprintf("invalid inherited ONBUILD trigger from base %q (%q): %s", s.cur.Base, raw, cleanMsg(err)), "")
			continue
		}
		node.StartLine, node.EndLine = position.Line, position.Line
		selected = append(selected, node)
	}
	// Refuse the full list before emitting even the first selected trigger step.
	if len(s.errs) != errorsBefore {
		return
	}
	firstStep := len(s.cur.Steps)
	defer func() { s.cur.OnbuildSteps = len(s.cur.Steps) - firstStep }()
	for _, node := range selected {
		before := len(s.errs)
		s.node(node)
		for _, err := range s.errs[before:] {
			err.Msg = fmt.Sprintf("inherited ONBUILD %q from base %q: %s", node.Original, s.cur.Base, err.Msg)
		}
	}
	s.pos = position
}
