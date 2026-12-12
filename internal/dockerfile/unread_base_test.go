package dockerfile

import (
	"strings"
	"testing"
)

// ctrsp check does not read the base image, so it cannot say that a variable
// the Dockerfile does not define is empty: the base's ENV may set it
// (USER $APP_UID on the .NET images).
func TestUndefinedVariableWarningWhenBaseIsUnread(t *testing.T) {
	const unread, empty = "the base image is not read here", "is not defined; it expands to an empty string"
	read := func(Stage) (BaseMetadata, error) { return BaseMetadata{Env: []string{"APP_UID=1654"}}, nil }
	for _, tc := range []struct {
		name, df string
		resolve  func(Stage) (BaseMetadata, error)
		want     string // "" = no warning about the variable
	}{
		{"external base, offline", "FROM a:1\nUSER $APP_UID\n", nil, unread},
		{"through an earlier stage", "FROM a:1 AS x\nFROM x AS y\nFROM y\nUSER $APP_UID\n", nil, unread},
		{"ARG default in a stage", "FROM a:1\nARG U=$APP_UID\nUSER $U\n", nil, unread},
		{"global ARG not declared in the stage: the hint stays", "ARG G=1\nFROM a:1\nUSER $G\n", nil, "declare it with ARG or ENV"},
		{"defined in the Dockerfile", "FROM a:1\nENV APP_UID=5\nUSER $APP_UID\n", nil, ""},
		{"scratch has no such variable", "FROM scratch\nUSER $APP_UID\n", nil, empty},
		{"scratch through a stage", "FROM scratch AS x\nFROM x\nUSER $APP_UID\n", nil, empty},
		{"FROM line of a second stage sees no base", "FROM a:1\nFROM b:1$APP_UID\n", nil, empty},
		{"base read, variable set", "FROM a:1\nUSER $APP_UID\n", read, ""},
		{"base read, variable not set", "FROM a:1\nUSER $OTHER\n", read, empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseWithOptions(strings.NewReader(tc.df), Options{ResolveBase: tc.resolve})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, w := range p.Warnings {
				if strings.Contains(w.Msg, "variable $") {
					got = append(got, w.Msg)
				}
			}
			switch {
			case tc.want == "" && len(got) > 0:
				t.Errorf("unexpected warning: %q", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Errorf("warnings %q, want one with %q", got, tc.want)
			}
		})
	}
}
