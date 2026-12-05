package main

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// version is set by the release build: -ldflags "-X main.version=v1.2.3".
// Without it the module version from the build info is used ("(devel)" for a
// build from a checkout).
var version = ""

// commit overrides the VCS revision from the build info: -ldflags
// "-X main.commit=$(git describe --always --dirty --abbrev=40)" (the "-dirty"
// suffix marks a modified tree). Needed in a git worktree, where Go
// only recognises a .git directory, walks up to the main checkout and stamps
// ITS commit and modified state (seen on the CI machine, D-074).
var commit = ""

// versionText is the output of "ctrsp version": the ctrsp version, the VCS
// commit (with "+dirty" for a modified tree), the Go version and platform, and
// the go-containerregistry version, for bug reports.
func versionText() string {
	v, rev, date, ggcr := version, "unknown", "", "unknown"
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v == "" {
			v = bi.Main.Version
		}
		dirty := false
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.time":
				date = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if dirty && rev != "unknown" {
			rev += "+dirty"
		}
		for _, d := range bi.Deps {
			if d.Path == "github.com/google/go-containerregistry" {
				ggcr = d.Version
				if d.Replace != nil {
					ggcr += " => " + d.Replace.Path + " " + d.Replace.Version
				}
			}
		}
	}
	if v == "" {
		v = "(devel)"
	}
	if commit != "" {
		rev, date = commit, "" // the stamped date belongs to the stamped revision
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ctrsp %s\n", v)
	fmt.Fprintf(&b, "commit: %s\n", rev)
	if date != "" {
		fmt.Fprintf(&b, "commit date: %s\n", date)
	}
	fmt.Fprintf(&b, "go: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "go-containerregistry: %s\n", ggcr)
	return b.String()
}

// versionShort is "<version> <commit>" for the provenance statement.
func versionShort() string {
	lines := strings.Split(versionText(), "\n")
	v := strings.TrimPrefix(lines[0], "ctrsp ")
	for _, l := range lines {
		if c, ok := strings.CutPrefix(l, "commit: "); ok {
			return v + " " + c
		}
	}
	return v
}
