package main

// Image history (D-141): one entry per instruction, with the text BuildKit
// writes (measured with docker buildx 0.30.1, 2026-12-29), so `docker history`
// shows the same steps for a ctrsp image as for a Docker image. Instructions
// that change only the config are marked empty_layer, as Docker marks them.
// ctrsp adds a comment Docker does not have: the tool and, for COPY/ADD and
// WORKDIR, what the step added or why it added no layer.

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// historyTool names the builder in every history comment.
func historyTool() string {
	v := currentVersion()
	if v == "" {
		v = "dev"
	}
	return "ctrsp " + v
}

// healthText is what BuildKit prints for HEALTHCHECK: its health config
// struct formatted with %q, i.e. &{["CMD-SHELL" "..."] "30s" "3s" "0s" "0s" '\x03'}
// (the retries count printed as a quoted character).
func healthText(test []string, interval, timeout, startPeriod, startInterval time.Duration, retries int) string {
	q := func(d time.Duration) string { return strconv.Quote(d.String()) }
	return fmt.Sprintf("&{%q %s %s %s %s %s}", test, q(interval), q(timeout), q(startPeriod), q(startInterval), strconv.QuoteRuneToASCII(rune(retries)))
}

func kvText(kvs []dockerfile.KV) string {
	parts := make([]string, len(kvs))
	for i, kv := range kvs {
		parts[i] = kv.Key + "=" + kv.Value
	}
	return strings.Join(parts, " ")
}

// fileOpText is BuildKit's text of COPY/ADD: --parents, --chown and --chmod in
// that order whatever the Dockerfile's order (--from, --link and --exclude are
// not shown), the sources (heredocs as <<NAME) and the destination.
func fileOpText(cmd string, op dockerfile.FileOp, chown string, parents bool) string {
	parts := []string{cmd}
	if parents {
		parts = append(parts, "--parents")
	}
	if chown != "" {
		parts = append(parts, "--chown="+chown)
	}
	if op.Chmod != "" {
		parts = append(parts, "--chmod="+op.Chmod)
	}
	parts = append(parts, op.Sources...)
	for _, in := range op.Inline {
		parts = append(parts, "<<"+in.Name)
	}
	return strings.Join(append(parts, op.Dest), " ")
}

// stepHistoryText is the created_by text of a step. ONBUILD gets an entry too,
// which Docker does not write (user decision, KD-019).
func stepHistoryText(step dockerfile.Step, workdir string, shell []string) (string, bool) {
	switch s := step.(type) {
	case dockerfile.OnbuildStep:
		return "ONBUILD " + s.Trigger, true
	case dockerfile.ArgStep:
		if s.Default != nil {
			return "ARG " + s.Name + "=" + *s.Default, true
		}
		return "ARG " + s.Name, true
	case dockerfile.EnvStep:
		return "ENV " + kvText(s.Vars), true
	case dockerfile.LabelStep:
		return "LABEL " + kvText(s.Labels), true
	case dockerfile.MaintainerStep:
		return "MAINTAINER " + s.Name, true
	case dockerfile.UserStep:
		return "USER " + s.User, true
	case dockerfile.ExposeStep:
		ps := make([]string, len(s.Ports))
		for i, p := range s.Ports {
			if !strings.Contains(p, "/") {
				p += "/tcp"
			}
			ps[i] = p
		}
		sort.Strings(ps)
		return fmt.Sprintf("EXPOSE %v", ps), true
	case dockerfile.VolumeStep:
		return fmt.Sprintf("VOLUME %v", s.Paths), true
	case dockerfile.StopSignalStep:
		return "STOPSIGNAL " + s.Signal, true
	case dockerfile.ShellStep:
		return fmt.Sprintf("SHELL %v", s.Shell), true
	case dockerfile.HealthcheckStep:
		test := s.Test
		if s.None {
			test = []string{"NONE"}
		}
		return "HEALTHCHECK " + healthText(test, s.Interval, s.Timeout, s.StartPeriod, s.StartInterval, s.Retries), true
	case dockerfile.EntrypointStep:
		return fmt.Sprintf("ENTRYPOINT %q", wrap(s.Cmd, s.Shell, shell)), true
	case dockerfile.CmdStep:
		return fmt.Sprintf("CMD %q", wrap(s.Cmd, s.Shell, shell)), true
	case dockerfile.WorkdirStep:
		return "WORKDIR " + workdir, true
	case dockerfile.CopyStep:
		return fileOpText("COPY", s.FileOp, s.Chown, s.Parents), true
	case dockerfile.AddStep:
		return fileOpText("ADD", s.FileOp, s.Chown, false), true
	}
	return "", false
}

// layerComment describes what a step's new layer holds.
func layerComment(l v1.Layer) string {
	st, ok := image.StatsOf(l)
	if !ok {
		return historyTool()
	}
	var parts []string
	add := func(n int, one, many string) {
		switch {
		case n == 1:
			parts = append(parts, "1 "+one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", n, many))
		}
	}
	add(st.Files, "file", "files")
	add(st.Dirs, "directory", "directories")
	add(st.Symlinks, "symlink", "symlinks")
	add(st.Links, "hard link", "hard links")
	if st.Files > 0 {
		parts = append(parts, fmt.Sprintf("%d bytes", st.Bytes))
	}
	if len(parts) == 0 {
		return historyTool() + ": empty layer"
	}
	return historyTool() + ": " + strings.Join(parts, ", ")
}

// Annotation keys ctrsp writes on every image manifest (D-141).
const (
	annBaseName         = "org.opencontainers.image.base.name"
	annBaseDigest       = "org.opencontainers.image.base.digest"
	annDockerfileDigest = "org.containersplice.dockerfile.digest"
)

// buildAnnotations are the manifest annotations of a built image: the base
// image (OCI standard keys; none for scratch) and the sha256 of the Dockerfile,
// minus the keys in drop.
func buildAnnotations(base BaseInfo, dockerfile []byte, drop map[string]bool) map[string]string {
	ann := map[string]string{annDockerfileDigest: "sha256:" + fmt.Sprintf("%x", sha256.Sum256(dockerfile))}
	if base.Digest.Hex != "" {
		ann[annBaseDigest] = base.Digest.String()
		if n := baseRefName(base.Name); n != "" {
			ann[annBaseName] = n
		}
	}
	for k := range drop {
		delete(ann, k)
	}
	return ann
}

// dropOwnAnnotations takes the keys of ctrsp's own annotations that the user
// set to an empty value (--annotation org.containersplice.dockerfile.digest=)
// out of the user's annotations and returns them: such a key is left out of
// the image instead of being written empty. Any other key keeps an empty value,
// as in docker buildx.
func dropOwnAnnotations(user map[string]string) map[string]bool {
	drop := map[string]bool{}
	for _, k := range []string{annBaseName, annBaseDigest, annDockerfileDigest} {
		if v, ok := user[k]; ok && v == "" {
			drop[k] = true
			delete(user, k)
		}
	}
	return drop
}

// baseRefName is the fully qualified form of a FROM reference
// (alpine:3.20@sha256:... -> docker.io/library/alpine:3.20@sha256:...).
func baseRefName(ref string) string {
	if ref == "" {
		return ""
	}
	r, dig, _ := strings.Cut(ref, "@")
	// A tag only when the reference names one (a ':' after the last '/'), or
	// when there is no digest either (then the build resolved "latest"):
	// alpine@sha256:... must not become alpine:latest@sha256:...
	hasTag := strings.Contains(r[strings.LastIndex(r, "/")+1:], ":")
	var out string
	if t, err := name.NewTag(r, name.WeakValidation); err == nil && (hasTag || dig == "") {
		out = t.Context().Name() + ":" + t.TagStr()
	} else if rp, err := name.NewRepository(r, name.WeakValidation); err == nil {
		out = rp.Name()
	} else {
		return ref
	}
	if strings.HasPrefix(out, name.DefaultRegistry+"/") {
		out = "docker.io/" + strings.TrimPrefix(out, name.DefaultRegistry+"/")
	}
	if dig != "" {
		out += "@" + dig
	}
	return out
}
