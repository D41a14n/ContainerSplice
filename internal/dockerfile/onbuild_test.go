package dockerfile

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func inheritedOptions(triggers ...string) Options {
	return Options{ResolveBase: func(Stage) (BaseMetadata, error) {
		return BaseMetadata{Env: []string{"BASE=/base", "KEEP=original"}, OnBuild: triggers}, nil
	}}
}

func TestInheritedOnbuildExpandsBeforeChild(t *testing.T) {
	opt := inheritedOptions("ARG TARGET=from-trigger", "ENV LOCATION=$BASE/$TARGET", "COPY source $LOCATION/")
	opt.BuildArgs = map[string]string{"TARGET": "override"}
	p, err := ParseWithOptions(strings.NewReader("FROM example/base\nLABEL location=$LOCATION\nENV KEEP=child\n"), opt)
	if err != nil {
		t.Fatal(err)
	}
	st := p.Stages[0]
	if !st.OnbuildResolved || len(st.InheritedOnBuild) != 3 || len(st.Steps) != 5 {
		t.Fatalf("unexpected inherited plan: %+v", st)
	}
	if copy := st.Steps[2].(CopyStep); copy.Dest != "/base/override/" {
		t.Fatalf("COPY dest %q", copy.Dest)
	}
	if got := st.Steps[3].(LabelStep).Labels[0].Value; got != "/base/override" {
		t.Fatalf("child expansion %q", got)
	}
	if len(p.UnusedArgs) != 0 {
		t.Fatalf("inherited ARG did not consume override: %v", p.UnusedArgs)
	}
}

func TestInheritedOnbuildConsumedOnlyOnce(t *testing.T) {
	source := "FROM scratch AS original\nONBUILD ENV MARK=trigger\nFROM original AS child\nLABEL a=$MARK\nONBUILD LABEL grandchild=yes\nFROM child\nLABEL b=$MARK\n"
	p, err := ParseWithOptions(strings.NewReader(source), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Stages[0].Steps[0].(OnbuildStep).Trigger; got != "ENV MARK=trigger" {
		t.Fatalf("authored trigger %q", got)
	}
	if got := p.Stages[1].Steps[0].(EnvStep).Vars[0].Value; got != "trigger" {
		t.Fatalf("child did not consume trigger: %q", got)
	}
	if !reflect.DeepEqual(p.Stages[2].InheritedOnBuild, []string{"LABEL grandchild=yes"}) {
		t.Fatalf("grandchild inherited original trigger: %v", p.Stages[2].InheritedOnBuild)
	}
	if _, ok := p.Stages[2].Steps[0].(LabelStep); !ok {
		t.Fatal("new child trigger did not run in grandchild")
	}
	if got := p.Stages[2].Steps[1].(LabelStep).Labels[0].Value; got != "trigger" {
		t.Fatalf("inherited ENV disappeared: %q", got)
	}
}

func TestInheritedOnbuildCopyStageDependency(t *testing.T) {
	opt := inheritedOptions("COPY --from=tools /tool /bin/tool")
	p, err := ParseWithOptions(strings.NewReader("FROM scratch AS tools\nCOPY tool /tool\nFROM external/base\n"), opt)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Stages[1].Steps[0].(CopyStep).FromStage; got != 0 {
		t.Fatalf("inherited COPY dependency %d", got)
	}
}

func TestInheritedOnbuildRunCannotBeEnabled(t *testing.T) {
	opt := inheritedOptions("ENV GOOD=1", "rUn echo unsafe")
	opt.AllowOnbuildRun = true
	p, err := ParseWithOptions(strings.NewReader("FROM external/base\nLABEL child=yes\n"), opt)
	var ce *ClassifiedError
	if !errors.As(err, &ce) || ce.Class != ClassRun || ce.Line != 1 || !strings.Contains(ce.Msg, "inherited") {
		t.Fatalf("want located inherited RUN rejection, got %v", err)
	}
	if len(p.Stages[0].Steps) != 1 || p.Stages[0].Steps[0].Kind() != "LABEL" {
		t.Fatalf("emitted partial inherited list: %+v", p.Stages[0].Steps)
	}
}

func TestInheritedOnbuildFiltersAndWarnings(t *testing.T) {
	for _, mode := range []string{"all", "env-only"} {
		t.Run(mode, func(t *testing.T) {
			opt := inheritedOptions("ENV KEPT=yes", "RUN never", "COPY missing /file")
			opt.IgnoreOnbuild = mode == "all"
			opt.IgnoreOnbuildWithoutEnv = mode == "env-only"
			p, err := ParseWithOptions(strings.NewReader("FROM external/base\n"), opt)
			if err != nil {
				t.Fatal(err)
			}
			wantSteps, wantWarnings := 0, 3
			if mode == "env-only" {
				wantSteps, wantWarnings = 1, 2
			}
			if len(p.Stages[0].Steps) != wantSteps || len(p.Warnings) != wantWarnings {
				t.Fatalf("steps/warnings %d/%d", len(p.Stages[0].Steps), len(p.Warnings))
			}
			for _, warning := range p.Warnings {
				if warning.Pos.Line != 1 || !strings.Contains(warning.Msg, "ignoring inherited ONBUILD") || !strings.Contains(warning.Msg, "change") {
					t.Fatalf("missing explicit warning: %+v", warning)
				}
			}
			if len(p.Stages[0].InheritedOnBuild) != 3 {
				t.Fatal("discarded triggers must still be marked for consumption")
			}
		})
	}
	opt := inheritedOptions("ENV A=1")
	opt.IgnoreOnbuild, opt.IgnoreOnbuildWithoutEnv = true, true
	if _, err := ParseWithOptions(strings.NewReader("FROM scratch\n"), opt); err == nil {
		t.Fatal("conflicting policies accepted")
	}
}

func TestInheritedOnbuildRejectsMalformedOrForbidden(t *testing.T) {
	for _, trigger := range []string{"", "FROM scratch", "ONBUILD ENV A=1", "MAINTAINER author", "BOGUS x", "ENV", "COPY", "ENV A=1\nLABEL x=y", "# escape=`\nENV A=1"} {
		t.Run(trigger, func(t *testing.T) {
			p, err := ParseWithOptions(strings.NewReader("FROM external/base\n"), inheritedOptions("ENV GOOD=1", trigger))
			if err == nil {
				t.Fatal("invalid trigger accepted")
			}
			if len(p.Stages[0].Steps) != 0 {
				t.Fatal("part of invalid trigger list was emitted")
			}
		})
	}
	opt := inheritedOptions("ENV A=1\nRUN never")
	opt.IgnoreOnbuildWithoutEnv = true
	if _, err := ParseWithOptions(strings.NewReader("FROM external/base\n"), opt); err == nil {
		t.Fatal("ENV-only mode accepted injected second instruction")
	}
}

func TestInheritedOnbuildResolutionScopeAndErrors(t *testing.T) {
	calls := 0
	opt := Options{ResolveBase: func(st Stage) (BaseMetadata, error) {
		calls++
		if st.Base != "external/base" || st.Index != 1 {
			t.Fatalf("unexpected resolver request: %+v", st)
		}
		return BaseMetadata{}, errors.New("configuration unavailable")
	}}
	p, err := ParseWithOptions(strings.NewReader("FROM scratch AS first\nFROM external/base\n"), opt)
	if err == nil || calls != 1 || !p.Stages[0].OnbuildResolved || p.Stages[1].OnbuildResolved {
		t.Fatalf("scope/resolution: calls=%d plan=%+v err=%v", calls, p, err)
	}
	opt.Strict = true
	calls = 0
	if _, err := ParseWithOptions(strings.NewReader("FROM external/base\n"), opt); err == nil || calls != 0 {
		t.Fatalf("invalid strict base resolved: calls=%d err=%v", calls, err)
	}
	p, err = ParseWithOptions(strings.NewReader("FROM external/base\n"), Options{})
	if err != nil || p.Stages[0].OnbuildResolved {
		t.Fatalf("offline external parse claims resolution: %v", err)
	}
}

func TestAuthoredOnbuildRemainsUnexpanded(t *testing.T) {
	p, err := ParseWithOptions(strings.NewReader("FROM scratch\nENV VALUE=parent\nONBUILD ENV VALUE=$VALUE\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Stages[0].Steps[1].(OnbuildStep).Trigger; got != "ENV VALUE=$VALUE" {
		t.Fatalf("authored trigger prematurely expanded: %q", got)
	}
}
