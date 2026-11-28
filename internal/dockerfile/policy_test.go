package dockerfile

import (
	"errors"
	"strings"
	"testing"
)

func TestOnbuild(t *testing.T) {
	// COPY trigger is allowed and stored verbatim.
	p, err := parse(t, "FROM scratch\nONBUILD COPY . /src\n", Options{})
	if err != nil || p.Stages[0].Steps[0].(OnbuildStep).Trigger != "COPY . /src" {
		t.Fatalf("%v %+v", err, p)
	}
	// RUNX is not RUN: it must not be classified as run-not-supported.
	var ce *ClassifiedError
	_, err = parse(t, td(t, "onbuild-ok.Dockerfile"), Options{})
	if !errors.As(err, &ce) || ce.Class != ClassRejected || ce.Line != 3 || !strings.Contains(ce.Msg, "RUNX") {
		t.Errorf("unknown ONBUILD trigger must be rejected (not run-not-supported): %v", err)
	}
	for _, ok := range []string{"ADD x /y", "env A=1", "Label a=b", "USER 1", "WORKDIR /w", "CMD [\"x\"]"} {
		if _, err := parse(t, "FROM scratch\nONBUILD "+ok+"\n", Options{}); err != nil {
			t.Errorf("ONBUILD %s: %v", ok, err)
		}
	}
	// RUN trigger, any case/spacing, is a hard error.
	_, err = parse(t, td(t, "onbuild-run.Dockerfile"), Options{})
	if !errors.As(err, &ce) || ce.Class != ClassRun || ce.Line != 2 || !strings.Contains(ce.Msg, "downstream") {
		t.Fatalf("want run-not-supported at line 2, got %v", err)
	}
	// Explicit opt-in stores it.
	if _, err = parse(t, "FROM scratch\nONBUILD RUN echo\n", Options{AllowOnbuildRun: true}); err != nil {
		t.Errorf("AllowOnbuildRun: %v", err)
	}
}

func TestStrictCopyFromImageWithAllowPlanned(t *testing.T) {
	src := "FROM scratch\nCOPY --from=busybox:1 /a /a\nCOPY --from=busybox@sha256:" + strings.Repeat("b", 64) + " /b /b\n"
	if _, err := parse(t, src, Options{AllowPlanned: true}); err != nil {
		t.Fatal(err)
	}
	_, err := parse(t, src, Options{AllowPlanned: true, Strict: true})
	var l ErrorList
	if !errors.As(err, &l) || len(l) != 1 || l[0].Class != ClassPolicy || l[0].Line != 2 {
		t.Fatalf("%v", err)
	}
}

func TestPartialPlanKeepsWarnings(t *testing.T) {
	p, err := parse(t, td(t, "warn-and-error.Dockerfile"), Options{})
	if err == nil || p == nil || len(p.Warnings) != 1 {
		t.Fatalf("plan=%v err=%v", p, err)
	}
}
