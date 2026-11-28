package dockerfile

import (
	"strings"
	"testing"
)

// FuzzIgnore: .dockerignore parsing and matching must never panic, and the
// result must be deterministic and independent of calls made before.
//
// Property: Excluded(p) called twice gives the same answer; an Ignore with no
// patterns excludes nothing; a pattern "p" never excludes the path "" (the
// context root is not matchable by ordinary patterns... if it is, the answer
// must at least be stable).
func FuzzIgnore(f *testing.F) {
	for _, s := range []string{
		"", "# c\n*.log\nnode_modules\n!keep.log\n**/tmp\n\n/build\n", "!", "!!a", "[", "[^", "a[", "\\", "**", "***", "/../x", "../*",
		"*\x00", "\xff\xfe", "a\r\nb\r\n", "  spaced  \n", "!**/*", "**/**/**/a", "a/**/b/**/c", "[[:alpha:]]", "?/?/?",
	} {
		f.Add(s, "a/b.log")
		f.Add(s, "")
		f.Add(s, "../etc/passwd")
		f.Add(s, "/abs")
		f.Add(s, "a/./b/../c")
		f.Add(s, "a\x00b")
	}
	f.Fuzz(func(t *testing.T, patterns, p string) {
		ig, err := ParseIgnore(strings.NewReader(patterns))
		if err != nil {
			if ig != nil {
				t.Fatalf("error with non-nil Ignore: %v", err)
			}
			return
		}
		a, ea := ig.Excluded(p)
		b, eb := ig.Excluded(p)
		if a != b || (ea == nil) != (eb == nil) {
			t.Fatalf("not deterministic for %q on %q", p, patterns)
		}
		_ = ig.Active()
		_ = ig.HasNegation()
		if !ig.Active() {
			if a || ea != nil {
				t.Fatalf("empty ignore excludes %q (%v, %v)", p, a, ea)
			}
		}
		// A nil receiver is a valid "ignore nothing".
		var nilIg *Ignore
		if x, e := nilIg.Excluded(p); x || e != nil {
			t.Fatal("nil Ignore must exclude nothing")
		}
	})
}
