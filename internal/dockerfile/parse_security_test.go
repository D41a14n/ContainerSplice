package dockerfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every RUN spelling we could think of must be a located run-not-supported
// error (or an ONBUILD-RUN one). The fuzz targets search for more; this table
// is the readable record. See docs/SECURITY-HARDENING.md.
func TestSecurityRunIsRejectedInEveryForm(t *testing.T) {
	forms := []string{
		"RUN id", "run id", "Run id", "rUn id", "RUN\tid", "  RUN id", "\tRUN id", "RUN [\"id\"]", "RUN [ \"sh\", \"-c\", \"id\" ]",
		"RUN \\\n  id", "RUN <<EOF\nid\nEOF", "RUN <<-EOF\n\tid\nEOF", "RUN --mount=type=cache,target=/x id", "RUN --network=none id",
		"RUN --security=insecure id", "RUN <<'EOF'\n$id\nEOF", "RUN python <<EOF\nprint(1)\nEOF", "RUN", "RUN # comment",
		"RUN id # trailing\n# comment\n  && id", "ONBUILD RUN id", "onbuild run id", "ONBUILD\tRUN id", "ONBUILD  RUN --mount=type=cache,target=/x id",
		"ONBUILD RUN <<EOF\nid\nEOF", "ONBUILD \\\n  RUN id",
	}
	for _, form := range forms {
		for _, head := range []string{"FROM scratch\n", "FROM scratch\r\n", "# escape=`\nFROM scratch\n", "ARG A=1\nFROM scratch AS s\nENV X=1\n", "# syntax=docker/dockerfile:1\nFROM scratch\n"} {
			src := head + form + "\n"
			if strings.Contains(head, "\r\n") {
				src = strings.ReplaceAll(src, "\n", "\r\n")
			}
			_, err := ParseWithOptions(strings.NewReader(src), Options{})
			var l ErrorList
			if !errors.As(err, &l) {
				t.Errorf("%q accepted", src)
				continue
			}
			ok := false
			for _, ce := range l {
				if ce.Class == ClassRun && ce.Line >= 1 && ce.Col >= 1 && ce.File == "Dockerfile" {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%q: no located run-not-supported error: %v", src, err)
			}
		}
	}
	// RUN-looking text that is NOT an instruction must not be rejected as RUN
	for _, ok := range []string{"CMD [\"RUN\"]", "ENV RUN=1", "LABEL run=RUN", "COPY RUN /RUN", "# RUN id", "COPY <<EOF /x\nRUN id\nEOF"} {
		if _, err := ParseWithOptions(strings.NewReader("FROM scratch\n"+ok+"\n"), Options{}); err != nil {
			var l ErrorList
			if errors.As(err, &l) {
				for _, ce := range l {
					if ce.Class == ClassRun {
						t.Errorf("%q wrongly rejected as RUN: %v", ok, err)
					}
				}
			}
		}
	}
}

// Finding L-1 (FIXED in this PR, found by FuzzParse): BuildKit reports an empty file and a bad
// "# escape=" directive without a location; the error now carries the line of the directive (or 1).
func TestParserErrorsFromDirectivesCarryAPosition(t *testing.T) {
	for src, wantLine := range map[string]int{
		"":                                  1,
		"#esCApe=0":                         1,
		"# syntax=x\n# escape=ab\nFROM x\n": 1, // BuildKit gives its own (imprecise) line here; we only fill in a missing one
		"\n\n":                              2,
	} {
		_, err := ParseWithOptions(strings.NewReader(src), Options{})
		var l ErrorList
		if !errors.As(err, &l) || len(l) == 0 {
			t.Fatalf("%q: want an error, got %v", src, err)
		}
		if l[0].Line != wantLine || l[0].File == "" {
			t.Errorf("%q: error at line %d (want %d): %v", src, l[0].Line, wantLine, err)
		}
	}
}

// Crafted files in testdata/security/dockerfile must all be refused as RUN.
func TestSecurityCraftedDockerfilesAreRejected(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "security", "dockerfile", "*.Dockerfile"))
	if len(files) < 5 {
		t.Fatalf("crafted Dockerfiles missing: %v", files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ParseWithOptions(strings.NewReader(string(b)), Options{File: filepath.Base(f)})
		var l ErrorList
		if !errors.As(err, &l) || l[0].Class != ClassRun || l[0].Line < 2 {
			t.Errorf("%s: want a located run-not-supported error, got %v", f, err)
		}
	}
}
