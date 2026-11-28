package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// Heredoc sources for COPY and ADD (COPY <<EOF /path, COPY <<-EOF, several
// heredocs, quoted delimiters). BuildKit's parser (D-014) already did the
// language work: the body has its leading tabs removed for <<-, and variables
// are expanded with ARG/ENV only for an UNQUOTED delimiter (a quoted one is
// kept verbatim). CRLF and NUL bytes in the body are kept as written. What is
// left here is the engine side.
//
// ASSUMPTIONS about BuildKit that the feature gate must confirm (D-030):
//  1. The file is created with mode 0644, root:root, unless --chmod/--chown say
//     otherwise; with --chmod the file gets exactly that mode.
//  2. The destination follows COPY: "COPY <<EOF /a/b" is the FILE /a/b; with a
//     trailing slash (or ".") the file is named after the delimiter word ("EOF").
//     Several heredocs need a directory destination.
//  3. Directories created above the file follow the same rules as a COPY of a
//     context file (D-021, D-027): they are not special for heredocs.
//
// Implementation: each body is written to a private 0700 temp directory (never
// the build context, removed on return) and the step is then handled by the
// SAME code as a COPY from that directory (copySpecs + AppendFiles). That is a
// deliberate choice: destination, --chown, --chmod, created-directory and mode
// rules cannot drift from COPY, at the price of one small temp file per
// heredoc. internal/image has no in-memory file source.

// maxHeredocBytes bounds the total body size of one instruction. A variable so
// tests can lower it.
var maxHeredocBytes = 16 << 20

// heredocFileName reports whether a heredoc delimiter can be used as the name
// of the file it creates.
func heredocFileName(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("heredoc delimiter %q cannot name a file", name)
	case strings.ContainsAny(name, "/\\\x00"):
		return fmt.Errorf("heredoc delimiter %q contains a path separator or NUL; it cannot name a file (not wired)", name)
	case strings.ContainsAny(name, "*?["):
		return fmt.Errorf("heredoc delimiter %q contains a wildcard character (not wired)", name)
	case len(name) > 255:
		return fmt.Errorf("heredoc delimiter is longer than 255 bytes")
	}
	return nil
}

// Every field of the parsed step and what happens to it for a heredoc source:
//
//	FileOp.Sources   must be empty (a heredoc mixed with file sources is refused)
//	FileOp.Inline    the heredocs (forwarded)
//	FileOp.Dest      forwarded to copySpecs (COPY destination rules)
//	FileOp.Chown     forwarded to copySpecs
//	FileOp.Chmod     forwarded to copySpecs
//	FileOp.Link      forwarded (no effect, as for COPY: every COPY is already its own layer)
//	FileOp.Exclude   REFUSED
//	CopyStep.From / FromStage   REFUSED (dispatch reaches COPY --from first, which refuses heredocs)
//	CopyStep.Parents REFUSED
//	AddStep.Checksum, KeepGit, Unpack, Remote   REFUSED
//
// heredocCopyStep and heredocAddStep check the step-level fields; heredocCopy
// does the work.
func heredocCopyStep(img v1.Image, s dockerfile.CopyStep, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	switch {
	case s.From != "" || s.FromStage >= 0:
		return nil, fmt.Errorf("COPY --from with a heredoc source is not wired into 'ctrsp build' yet")
	case s.Parents:
		return nil, fmt.Errorf("COPY --parents with a heredoc source is not wired into 'ctrsp build' yet")
	}
	return heredocCopy(img, "COPY", s.FileOp, s.Text(), workdir, bo, inspect)
}

func heredocAddStep(img v1.Image, s dockerfile.AddStep, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	switch {
	case len(s.Remote) > 0:
		return nil, fmt.Errorf("ADD of a URL or git source is not wired into 'ctrsp build' (it needs network at build time)")
	case s.Checksum != "" || s.KeepGit != nil || s.Unpack != nil:
		return nil, fmt.Errorf("ADD --checksum/--keep-git-dir/--unpack apply to remote sources and are not wired into 'ctrsp build'")
	}
	return heredocCopy(img, "ADD", s.FileOp, s.Text(), workdir, bo, inspect)
}

// heredocCopy builds the layer of one COPY or ADD step whose sources are
// heredocs. kind is "COPY" or "ADD" (error messages only).
func heredocCopy(img v1.Image, kind string, op dockerfile.FileOp, text, workdir string, bo buildOpts, inspect bool) (v1.Image, error) {
	switch {
	case len(op.Sources) > 0:
		return nil, fmt.Errorf("%s mixes heredoc and file sources: not wired into 'ctrsp build' yet (use one instruction per kind)", kind)
	case len(op.Exclude) > 0:
		return nil, fmt.Errorf("%s --exclude with a heredoc source is not wired into 'ctrsp build' yet", kind)
	}
	var total int
	seen := map[string]string{} // lower-cased delimiter -> delimiter as written
	names := make([]string, 0, len(op.Inline))
	for _, f := range op.Inline {
		if err := heredocFileName(f.Name); err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
		// case-insensitive: "EOF" and "eof" would be one file on a case-insensitive filesystem
		if prev, dup := seen[strings.ToLower(f.Name)]; dup {
			return nil, fmt.Errorf("%s: the heredoc delimiters %q and %q are the same file name (compared case-insensitively; not wired)", kind, prev, f.Name)
		}
		seen[strings.ToLower(f.Name)] = f.Name
		if total += len(f.Data); total > maxHeredocBytes {
			return nil, fmt.Errorf("%s: heredoc bodies add up to more than %d bytes (limit)", kind, maxHeredocBytes)
		}
		names = append(names, f.Name)
	}
	dir, err := os.MkdirTemp("", "cf-heredoc-*") // 0700
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for _, f := range op.Inline {
		p := filepath.Join(dir, f.Name)
		if err := os.WriteFile(p, []byte(f.Data), 0o600); err != nil {
			return nil, err
		}
		if err := os.Chmod(p, 0o644); err != nil { // independent of the umask
			return nil, err
		}
	}
	step := dockerfile.CopyStep{
		FileOp:    dockerfile.FileOp{Sources: names, Dest: op.Dest, Chown: op.Chown, Chmod: op.Chmod, Link: op.Link},
		FromStage: -1,
	}
	specs, err := copySpecs(step, dir, workdir, nil)
	if err != nil {
		return nil, fmt.Errorf("%s", strings.Replace(err.Error(), "COPY", kind, 1))
	}
	return image.AppendFiles(img, specs, bo.appendOpts(text, inspect))
}
