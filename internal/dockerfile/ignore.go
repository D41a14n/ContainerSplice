package dockerfile

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// Ignore is a parsed .dockerignore with Docker's exact matching semantics
// (same library Docker uses: last matching pattern wins, "!" re-includes,
// "**" matches across directories).
type Ignore struct {
	Patterns []string
	pm       *patternmatcher.PatternMatcher
}

// ParseIgnore reads .dockerignore content.
func ParseIgnore(r io.Reader) (*Ignore, error) {
	pats, err := ignorefile.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf(".dockerignore: %w", err)
	}
	pm, err := patternmatcher.New(pats)
	if err != nil {
		return nil, fmt.Errorf(".dockerignore: %w", err)
	}
	return &Ignore{Patterns: pats, pm: pm}, nil
}

// Excluded reports whether a context-relative, slash-separated path is excluded.
func (i *Ignore) Excluded(path string) (bool, error) {
	if i == nil || i.pm == nil {
		return false, nil
	}
	return i.pm.MatchesOrParentMatches(filepath.ToSlash(path))
}

// Active reports whether the ignore file has at least one pattern.
func (i *Ignore) Active() bool { return i != nil && len(i.Patterns) > 0 }

// HasNegation reports whether any pattern starts with "!" (a re-include rule),
// in which case excluded directories cannot be pruned without looking inside.
func (i *Ignore) HasNegation() bool {
	if i == nil {
		return false
	}
	for _, p := range i.Patterns {
		if strings.HasPrefix(p, "!") {
			return true
		}
	}
	return false
}

// LoadIgnore finds and parses the ignore file for a build. Like Docker it
// prefers "<dockerfile>.dockerignore" next to the Dockerfile over
// "<context>/.dockerignore". It returns an empty Ignore when neither exists.
// An empty dockerfilePath (Dockerfile read from stdin) uses the context's file only.
func LoadIgnore(contextDir, dockerfilePath string) (*Ignore, string, error) {
	cands := []string{filepath.Join(contextDir, ".dockerignore")}
	if dockerfilePath != "" {
		cands = append([]string{dockerfilePath + ".dockerignore"}, cands...)
	}
	for _, p := range cands {
		f, err := os.Open(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, p, err
		}
		defer f.Close()
		ig, err := ParseIgnore(f)
		return ig, p, err
	}
	ig, _ := ParseIgnore(emptyReader{})
	return ig, "", nil
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }
