package main

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moby/patternmatcher"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// COPY --exclude=PATTERN (BuildKit 1.7+). Semantics measured against Docker
// 29.9.2 by hand (D-031, gate pending), not guessed:
//   - a pattern is matched, with the .dockerignore matcher (moby/patternmatcher),
//     against the path RELATIVE TO THE SOURCE DIRECTORY, so "COPY --exclude=*.log sub /d/"
//     drops sub/x.log but keeps sub/deep/y.log, and "--exclude=sub/*.log" does not
//     match anything when the source is "sub";
//   - "*" does not cross "/", "**" does; a match on a directory drops its subtree;
//   - it applies to what a DIRECTORY source contains; a file source, also one found by a
//     wildcard, is copied even if a pattern names it;
//   - several --exclude flags add up; the build context's .dockerignore still applies first.
//
// Everything else fails loudly: negation ("!"), absolute or "./" patterns, "..",
// empty patterns, --exclude together with --parents, heredocs or --from.

// excludeMatcher validates the patterns and builds the matcher.
func excludeMatcher(pats []string) (*patternmatcher.PatternMatcher, error) {
	for _, p := range pats {
		switch {
		case p == "":
			return nil, fmt.Errorf("COPY --exclude with an empty pattern")
		case strings.HasPrefix(p, "!"):
			return nil, fmt.Errorf("COPY --exclude=%q: negated patterns are not wired into 'ctrsp build' yet", p)
		case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "./"):
			return nil, fmt.Errorf("COPY --exclude=%q: patterns are relative to the source; a leading '/' or './' is not wired into 'ctrsp build' yet", p)
		case strings.Contains(p, "\\"):
			return nil, fmt.Errorf("COPY --exclude=%q: backslashes are not wired into 'ctrsp build' yet", p)
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("COPY --exclude=%q contains '..'", p)
			}
		}
	}
	pm, err := patternmatcher.New(pats)
	if err != nil {
		return nil, fmt.Errorf("COPY --exclude: %w", err)
	}
	return pm, nil
}

// copySpecsExclude is copySpecs for a COPY with --exclude: the sources are
// resolved by copySpecs as usual (without the flag), then every directory
// source gets the exclusion on top of whatever .dockerignore set.
func copySpecsExclude(s dockerfile.CopyStep, ctxDir, workdir string, ig *dockerfile.Ignore) ([]image.FileSpec, error) {
	if s.Parents {
		return nil, fmt.Errorf("COPY --parents/--exclude are not wired into 'ctrsp build' yet")
	}
	pm, err := excludeMatcher(s.Exclude)
	if err != nil {
		return nil, err
	}
	plain := s
	plain.Exclude = nil
	specs, err := copySpecs(plain, ctxDir, workdir, ig)
	if err != nil {
		return nil, err
	}
	for i := range specs {
		st, err := os.Stat(specs[i].Src)
		if err != nil || !st.IsDir() {
			continue // file sources are never filtered (checked against Docker)
		}
		prev := specs[i].Exclude
		specs[i].Exclude = func(rel string) bool {
			if prev != nil && prev(rel) {
				return true
			}
			ex, _ := pm.MatchesOrParentMatches(path.Clean(filepath.ToSlash(rel)))
			return ex
		}
		specs[i].PruneExcluded = !ig.HasNegation() // --exclude has no negation; only a .dockerignore "!" rule needs the walk to continue
	}
	return specs, nil
}
