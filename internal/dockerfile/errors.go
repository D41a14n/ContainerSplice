package dockerfile

import (
	"fmt"
	"strings"
)

// Class says why a Dockerfile (or a part of it) was refused.
type Class string

const (
	// ClassSyntax: the text is not a valid Dockerfile (bad flag, missing argument, ...).
	ClassSyntax Class = "syntax"
	// ClassRun: a RUN instruction. ContainerSplice never executes code.
	ClassRun Class = "run-not-supported"
	// ClassRejected: valid Dockerfile that ContainerSplice will never support
	// (unknown instruction, ...). See docs/language.md "Rejected".
	ClassRejected Class = "rejected"
	// ClassPlanned: valid Dockerfile feature that is on the roadmap but not in v1.
	// See docs/language.md "Planned".
	ClassPlanned Class = "planned-not-in-v1"
	// ClassSemantic: well-formed lines that do not make sense together
	// (undefined stage, duplicate stage name, undefined FROM variable, ...).
	ClassSemantic Class = "semantic"
	// ClassPolicy: refused by an option such as Strict (FROM must be digest-pinned).
	ClassPolicy Class = "policy"
)

// ClassifiedError is a located, classified error. Line and Col are 1-based;
// Col is 0 when unknown.
type ClassifiedError struct {
	Class Class
	File  string
	Line  int
	Col   int
	Msg   string
	Hint  string // what to do instead; may be empty
	Src   string // the offending source line (trimmed); may be empty
}

func (e *ClassifiedError) Error() string {
	var b strings.Builder
	b.WriteString(e.Location())
	b.WriteString(": ")
	b.WriteString(e.Msg)
	if e.Hint != "" {
		b.WriteString("\n  hint: ")
		b.WriteString(e.Hint)
	}
	return b.String()
}

// Location formats file:line:col, omitting what is unknown.
func (e *ClassifiedError) Location() string {
	f := e.File
	if f == "" {
		f = "Dockerfile"
	}
	switch {
	case e.Line > 0 && e.Col > 0:
		return fmt.Sprintf("%s:%d:%d", f, e.Line, e.Col)
	case e.Line > 0:
		return fmt.Sprintf("%s:%d", f, e.Line)
	}
	return f
}

// ErrorList is returned by Parse when the input has one or more problems. It
// supports errors.As(err, &*ClassifiedError) through Unwrap() []error.
type ErrorList []*ClassifiedError

func (l ErrorList) Error() string {
	parts := make([]string, len(l))
	for i, e := range l {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "\n")
}

// Unwrap lets errors.Is/As see every contained error.
func (l ErrorList) Unwrap() []error {
	out := make([]error, len(l))
	for i, e := range l {
		out[i] = e
	}
	return out
}

const runHint = "ContainerSplice builds images from files only: it never executes code, so there is no shell, " +
	"no package install and no network at build time. Do the work RUN would do once, outside ContainerSplice: " +
	"bake it into a golden base image (built with docker/buildah, pinned by digest in FROM), or use a real " +
	"builder (docker buildx, buildah) for that step, then use ContainerSplice to add your files, ENV and metadata on top"

func runError(file string, line, col int, src string, heredoc, mount bool) *ClassifiedError {
	msg := "RUN is not supported"
	switch {
	case heredoc:
		msg += " (heredoc script form): the script would have to be executed"
	case mount:
		msg += " (--mount form): mounts only make sense for a running build step"
	default:
		msg += ": the command would have to be executed"
	}
	return &ClassifiedError{Class: ClassRun, File: file, Line: line, Col: col, Msg: msg, Hint: runHint, Src: src}
}
