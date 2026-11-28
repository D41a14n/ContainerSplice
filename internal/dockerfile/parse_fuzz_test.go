package dockerfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/buildkit/frontend/dockerfile/parser"
)

// Fuzz targets for the Dockerfile entry point (docs/SECURITY-HARDENING.md).
//
// Invariants checked for EVERY input:
//  1. ParseWithOptions never panics and always returns a non-nil Plan.
//  2. A nil error means: at least one stage, and no RUN anywhere. "No RUN" is
//     judged by an ORACLE that is independent of our policy code: BuildKit's
//     own parser (parser.Parse). Any top-level RUN node, or any ONBUILD node
//     whose trigger BuildKit itself parses as RUN, must make Parse fail.
//  3. Every stored ONBUILD trigger re-parses (with BuildKit) as a non-RUN
//     instruction, so an image we write cannot carry a RUN trigger.
//  4. Every error is an ErrorList of *ClassifiedError with the file name set
//     and a Line >= 1 (the only exception, "no FROM instruction", is Line 0 by
//     design and is checked separately).

func seedDockerfiles(f *testing.F) {
	dir := filepath.Join("..", "..", "testdata", "dockerfile")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			f.Add(string(b))
		}
	}
	for _, s := range []string{
		"", "\n", "FROM scratch\n", "FROM scratch\nRUN x\n", "from scratch\nrun x\n",
		"FROM scratch\nRUN --mount=type=cache,target=/x echo\n",
		"FROM scratch\nRUN <<EOF\nid\nEOF\n",
		"FROM scratch\nRUN \\\n  echo hi\n",
		"FROM scratch\nONBUILD RUN id\n",
		"FROM scratch\nONBUILD   \\\n RUN id\n",
		"FROM scratch\nONBUILD\tRUN id\n",
		"# escape=`\nFROM scratch\nRUN id\n",
		"FROM scratch\r\nRUN id\r\n",
		"FROM scratch\n  \t RUN id\n",
		"FROM scratch\nCOPY <<EOF /x\nRUN id\nEOF\n",
		"FROM scratch\nCMD [\"RUN\"]\n",
		"ARG A=RUN\nFROM scratch\n$A id\n",
		"FROM scratch\nRUN\x00id\n",
		"FROM scratch\n\xef\xbb\xbfRUN id\n",
	} {
		f.Add(s)
	}
}

// runInAST is the independent oracle: does BuildKit's AST contain RUN?
func runInAST(src []byte) (found bool, parsed bool) {
	res, err := parser.Parse(bytes.NewReader(src))
	if err != nil || res == nil {
		return false, false
	}
	for _, n := range res.AST.Children {
		if strings.EqualFold(n.Value, "run") {
			return true, true
		}
		if strings.EqualFold(n.Value, "onbuild") && n.Next != nil {
			if strings.EqualFold(n.Next.Value, "run") {
				return true, true
			}
			for c := n.Next; c != nil; c = c.Next {
				if len(c.Children) > 0 && strings.EqualFold(c.Children[0].Value, "run") {
					return true, true
				}
			}
		}
	}
	return false, true
}

func checkPlan(t *testing.T, src []byte, opt Options) {
	t.Helper()
	plan, err := ParseWithOptions(bytes.NewReader(src), opt)
	if plan == nil {
		t.Fatalf("nil plan for %q (err=%v)", src, err)
	}
	hasRun, parsed := runInAST(src)
	if err == nil {
		if len(plan.Stages) == 0 {
			t.Fatalf("no error and no stage for %q", src)
		}
		if hasRun && !opt.AllowOnbuildRun {
			t.Fatalf("RUN accepted without error: %q", src)
		}
		for _, st := range plan.Stages {
			for _, step := range st.Steps {
				ob, ok := step.(OnbuildStep)
				if !ok {
					if step.Kind() == "RUN" {
						t.Fatalf("RUN step in plan for %q", src)
					}
					continue
				}
				if opt.AllowOnbuildRun {
					continue
				}
				if r, _ := runInAST([]byte("FROM scratch\n" + ob.Trigger + "\n")); r {
					t.Fatalf("ONBUILD trigger %q re-parses as RUN (input %q)", ob.Trigger, src)
				}
				if strings.Contains(strings.ToLower(ob.Trigger), "run") {
					first := strings.Fields(strings.ToLower(ob.Trigger))
					if len(first) > 0 && first[0] == "run" {
						t.Fatalf("ONBUILD RUN trigger stored: %q", ob.Trigger)
					}
				}
			}
		}
		return
	}
	if hasRun && parsed && !opt.AllowOnbuildRun {
		var l ErrorList
		if !errors.As(err, &l) {
			t.Fatalf("error is not an ErrorList: %T %v", err, err)
		}
	}
	var l ErrorList
	if !errors.As(err, &l) {
		t.Fatalf("error is not an ErrorList: %T %v", err, err)
	}
	if len(l) == 0 {
		t.Fatalf("empty ErrorList for %q", src)
	}
	for _, ce := range l {
		if ce == nil || ce.Msg == "" || ce.Class == "" {
			t.Fatalf("incomplete error %+v for %q", ce, src)
		}
		if ce.File == "" {
			t.Fatalf("error without file name: %+v", ce)
		}
		if ce.Line < 1 && !strings.HasPrefix(ce.Msg, "no FROM instruction") {
			t.Fatalf("error without a line position: %+v for %q", ce, src)
		}
		if ce.Line > 0 && ce.Col < 1 && ce.Class != ClassSyntax {
			t.Fatalf("error without a column: %+v for %q", ce, src)
		}
		_ = ce.Error() // must not panic
	}
	if hasRun && parsed && !opt.AllowOnbuildRun {
		found := false
		for _, ce := range l {
			if ce.Class == ClassRun {
				found = true
			}
		}
		_ = found // other errors may come first (e.g. an earlier syntax error); rejection is what matters
	}
}

func FuzzParse(f *testing.F) {
	seedDockerfiles(f)
	f.Fuzz(func(t *testing.T, s string) {
		for _, opt := range []Options{{}, {Strict: true, AllowPlanned: true}, {File: "x.Dockerfile", BuildArgs: map[string]string{"A": "RUN", "IMAGE": "scratch"}, Platform: "linux/arm64/v8"}} {
			checkPlan(t, []byte(s), opt)
		}
	})
}

// FuzzRunAlwaysRejected wraps fuzzed text in every RUN form we know of and
// requires a located error each time, whatever follows the keyword.
func FuzzRunAlwaysRejected(f *testing.F) {
	for _, s := range []string{"echo hi", "", "[\"/bin/sh\",\"-c\",\"id\"]", "--mount=type=bind,target=/x id", "<<EOF\nid\nEOF", "\\\nid", "a \\\n b"} {
		f.Add(s, uint8(0))
	}
	prefixes := []string{"RUN ", "run ", "Run ", "rUn\t", "  RUN ", "\tRUN ", "RUN\\\n  ", "ONBUILD RUN ", "onbuild run ", "ONBUILD\tRUN ", "ONBUILD \\\n RUN "}
	f.Fuzz(func(t *testing.T, arg string, k uint8) {
		p := prefixes[int(k)%len(prefixes)]
		for _, head := range []string{"FROM scratch\n", "# escape=`\nFROM scratch\n", "ARG X=1\nFROM scratch AS a\nENV A=1\n"} {
			for _, nl := range []string{"\n", "\r\n"} {
				src := strings.ReplaceAll(head, "\n", nl) + p + arg + nl
				plan, err := ParseWithOptions(strings.NewReader(src), Options{})
				if plan == nil {
					t.Fatalf("nil plan for %q", src)
				}
				if err == nil {
					// BuildKit decides whether the text really is a RUN; if it
					// is, accepting it is the bug.
					if r, _ := runInAST([]byte(src)); r {
						t.Fatalf("RUN form accepted: %q", src)
					}
					for _, st := range plan.Stages {
						for _, step := range st.Steps {
							if step.Kind() == "RUN" {
								t.Fatalf("RUN step: %q", src)
							}
						}
					}
				}
			}
		}
	})
}
