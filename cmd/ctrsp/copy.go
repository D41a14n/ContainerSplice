package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// copySpecs turns one COPY step into engine FileSpecs. Rules (docs/language.md):
//   - the base image is not inspected, so a destination is a directory only if it
//     ends in "/" or is "." / ".."; anything else is a file path;
//   - several sources need a directory destination;
//   - every source is resolved with symlink evaluation and must stay inside the
//     build context; symlinks found inside copied directories are stored as
//     symlinks and never followed;
//   - wildcard sources (* ? [..], per path element, no **) are expanded against
//     the context in sorted order; a wildcard matching nothing is an error;
//   - .dockerignore (ig) removes entries from the context before matching: an
//     ignored source is an error, ignored files below a directory are skipped;
//   - --parents keeps each source's context path below the destination (or the
//     part after a "/./" pivot); the destination is then always a directory and
//     the copied parent directories take the context directories' modes (or the
//     --chmod value) and the --chown owner, replacing a base directory of the
//     same name, as Docker does (measured, buildx 0.30.1);
//   - anything the engine cannot do exactly fails loudly.
func copySpecs(s dockerfile.CopyStep, ctxDir, workdir string, ig *dockerfile.Ignore) ([]image.FileSpec, error) {
	switch {
	case s.From != "":
		return nil, fmt.Errorf("COPY --from is not wired into 'ctrsp build' yet")
	case len(s.Inline) > 0:
		return nil, fmt.Errorf("COPY heredoc sources are not wired into 'ctrsp build' yet")
	case len(s.Exclude) > 0:
		return nil, fmt.Errorf("internal error: COPY --exclude goes through copySpecsExclude")
	}
	// --link is applied by the caller (AppendOptions.Link): it changes the directory entries, not the sources.
	var mode fs.FileMode
	hasChmod := false
	if s.Chmod != "" {
		m, err := image.ParseChmod(s.Chmod)
		if err != nil {
			return nil, fmt.Errorf("COPY --chmod=%w", err)
		}
		mode, hasChmod = m, true
	}
	var uid, gid int
	if s.Chown != "" {
		u, g, _ := strings.Cut(s.Chown, ":")
		if g == "" {
			g = u
		}
		var e1, e2 error
		uid, e1 = strconv.Atoi(u)
		gid, e2 = strconv.Atoi(g)
		if e1 != nil || e2 != nil {
			return nil, fmt.Errorf("COPY --chown=%q: only numeric uid[:gid] is supported (no /etc/passwd lookup without running code)", s.Chown)
		}
	}
	rawDest := s.Dest
	destIsDir := strings.HasSuffix(rawDest, "/") || rawDest == "." || rawDest == ".." ||
		strings.HasSuffix(rawDest, "/.") || strings.HasSuffix(rawDest, "/..") || s.Parents
	dest := rawDest
	if !path.IsAbs(dest) {
		dest = path.Join(workdir, dest)
	}
	dest = path.Clean(dest)
	// Absolute first, then resolved: on Windows the working directory keeps the letter case it was typed in ("cd
	// c:\myapp"), and only EvalSymlinks of the whole path gives the case that the resolved sources below have.
	root, err := filepath.Abs(ctxDir)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		return nil, fmt.Errorf("build context %s: %w", ctxDir, err)
	}
	var names []string // context-relative, cleaned, slash-separated
	// --parents: per entry of names, the context directory its kept path starts
	// from. Kept per entry, not per name: one name can come from two sources with
	// different pivots (review of PR #249).
	var pivotOf []string
	for _, src := range s.Sources {
		if strings.Contains(src, "**") {
			return nil, fmt.Errorf("COPY source %q: '**' is not supported by COPY (Docker does not support it either); use a directory source", src)
		}
		pivot := "."
		// Docker pivots on the FIRST "/./" (measured in the review of PR #249)
		if i := strings.Index(src, "/./"); s.Parents && i >= 0 {
			pivot = path.Clean(src[:i])
			if strings.ContainsAny(pivot, "*?[") {
				return nil, fmt.Errorf("COPY --parents source %q: wildcards before the /./ pivot are not supported", src)
			}
		}
		first := len(names)
		clean := filepath.Clean(filepath.FromSlash(src))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("COPY source %q is outside the build context", src)
		}
		if !strings.ContainsAny(src, "*?[") {
			names = append(names, filepath.ToSlash(clean))
			pivotOf = append(pivotOf, pivot)
			continue
		}
		matches, err := globContext(root, filepath.ToSlash(clean))
		if err != nil {
			return nil, fmt.Errorf("COPY source %q: %w", src, err)
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("COPY source %q: wildcard matches no files in the build context", src)
		}
		var kept []string
		for _, m := range matches {
			if ex, err := ig.Excluded(m); err != nil {
				return nil, fmt.Errorf(".dockerignore: %w", err)
			} else if !ex {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			return nil, fmt.Errorf("COPY source %q: all %d matches are excluded by .dockerignore", src, len(matches))
		}
		names = append(names, kept...)
		for range names[first:] {
			pivotOf = append(pivotOf, pivot)
		}
	}
	if len(names) > 1 && !destIsDir {
		return nil, fmt.Errorf("COPY with several sources needs a destination ending in / (got %q)", rawDest)
	}
	var out []image.FileSpec
	for ni, name := range names {
		clean := filepath.FromSlash(name)
		real, err := filepath.EvalSymlinks(filepath.Join(root, clean))
		if err != nil {
			return nil, fmt.Errorf("COPY source %q: %w", name, err)
		}
		real, _ = filepath.Abs(real)
		if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
			return nil, fmt.Errorf("COPY source %q resolves through a symlink to %s, outside the build context", name, real)
		}
		st, err := os.Stat(real)
		if err != nil {
			return nil, fmt.Errorf("COPY source %q: %w", name, err)
		}
		sp := image.FileSpec{Src: real, UID: uid, GID: gid, Dest: dest}
		// Docker applies --chmod to files and directories alike.
		sp.Mode, sp.ModeSet, sp.DirMode, sp.DirModeSet = mode, hasChmod, mode, hasChmod
		kept := ""
		if s.Parents {
			kept = name
			pv := pivotOf[ni]
			if pv != "." {
				if name == pv {
					kept = "."
				} else if !strings.HasPrefix(name, pv+"/") {
					return nil, fmt.Errorf("COPY --parents source %q is not below its pivot %q", name, pv)
				} else {
					kept = strings.TrimPrefix(name, pv+"/")
				}
			}
			if kept == "." {
				// Docker refuses these too (--parents . /out/, --parents a/./ /out/)
				return nil, fmt.Errorf("COPY --parents source %q keeps no path below the destination; name a path in the build context", name)
			}
			sp.Dest = path.Join(dest, kept)
			var dirs []string
			for d := path.Dir(kept); d != "." && d != "/"; d = path.Dir(d) {
				dirs = append(dirs, d)
			}
			// No dedupe: a parent shared by several sources takes the attributes of
			// the LAST one, as in Docker; later specs win in the engine.
			for i := len(dirs) - 1; i >= 0; i-- {
				d := dirs[i]
				pd := path.Join(dest, d)
				ctxPath := filepath.Join(root, filepath.FromSlash(path.Join(pv, d)))
				out = append(out, image.FileSpec{Mkdir: true, Replace: true, Src: ctxPath, Dest: pd, UID: uid, GID: gid,
					DirMode: mode, DirModeSet: hasChmod})
			}
		}
		excluded, err := ig.Excluded(name)
		if err != nil {
			return nil, fmt.Errorf(".dockerignore: %w", err)
		}
		if st.IsDir() {
			if ig.Active() {
				// Match on the context path, not the symlink-resolved one, like Docker.
				prefix := ""
				if name != "." {
					prefix = name + "/"
				}
				sp.Exclude = func(rel string) bool {
					ex, _ := ig.Excluded(prefix + rel)
					return ex
				}
				sp.PruneExcluded = !ig.HasNegation()
			}
			if excluded && name != "." && !anyIncluded(sp, real) {
				return nil, fmt.Errorf("COPY source %q is excluded by .dockerignore", name)
			}
		} else {
			if excluded {
				return nil, fmt.Errorf("COPY source %q is excluded by .dockerignore", name)
			}
			if destIsDir && !s.Parents {
				sp.Dest = path.Join(dest, filepath.Base(clean))
			}
		}
		out = append(out, sp)
		if s.Parents && st.IsDir() && kept != "." {
			// the copied directory is part of the kept path: it keeps its context mode
			// (or exactly --chmod) like the parents above it (measured, probe q4)
			out = append(out, image.FileSpec{Mkdir: true, Replace: true, Src: real, Dest: sp.Dest, UID: uid, GID: gid,
				DirMode: mode, DirModeSet: hasChmod})
		}
	}
	return out, nil
}

// anyIncluded reports whether a directory source keeps at least one entry
// after exclusion (a "!" rule can re-include a child of an excluded directory).
func anyIncluded(sp image.FileSpec, real string) bool {
	found := false
	_ = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(real, p)
		if rel != "." && !sp.Exclude(filepath.ToSlash(rel)) {
			found = true
		}
		return nil
	})
	return found
}

// globContext expands a cleaned, slash-separated, context-relative pattern with
// path.Match semantics per element (so '*' never crosses '/'), walking the
// context root with sorted directory reads. Results are sorted and unique.
func globContext(root, pattern string) ([]string, error) {
	cur := []string{""}
	for _, seg := range strings.Split(pattern, "/") {
		var next []string
		for _, base := range cur {
			if !strings.ContainsAny(seg, "*?[") {
				if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(base), seg)); err == nil {
					next = append(next, path.Join(base, seg))
				}
				continue
			}
			if _, err := path.Match(seg, ""); err != nil {
				return nil, err
			}
			ents, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(base)))
			if err != nil {
				continue // base is not a directory
			}
			for _, e := range ents { // ReadDir returns entries sorted by name
				if ok, _ := path.Match(seg, e.Name()); ok {
					next = append(next, path.Join(base, e.Name()))
				}
			}
		}
		cur = next
	}
	sort.Strings(cur)
	return cur, nil
}
