// Command ctrsp builds container images from the file-oriented subset of the Dockerfile language.
//
//	ctrsp check [-f Dockerfile] [--strict] [--build-arg K=V] [--platform os/arch] [--target NAME]
//	ctrsp build [same flags] (--layout DIR | -t REF --push | --push=REF | -o ...) [CONTEXT]
//	ctrsp version
//
// Exit codes: 0 ok, 1 the Dockerfile is invalid or uses unsupported features,
// 2 usage or I/O error, 3 reserved.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

const (
	exitOK      = 0
	exitInvalid = 1
	exitUsage   = 2
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type buildArgs map[string]string

func (b buildArgs) String() string { return "" }
func (b buildArgs) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if k == "" {
		return errors.New("build-arg must be KEY or KEY=VALUE")
	}
	if !ok {
		val = os.Getenv(k)
	}
	b[k] = val
	return nil
}

// labelArgs is the repeatable --label K=V flag; "K" alone sets an empty value, as Docker.
type labelArgs map[string]string

func (l labelArgs) String() string { return "" }
func (l labelArgs) Set(v string) error {
	k, val, _ := strings.Cut(v, "=")
	if k == "" {
		return errors.New("label must be KEY=VALUE")
	}
	l[k] = val
	return nil
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// pushFlag is --push: a boolean that pushes the -t names, as docker buildx
// (D-073). The form --push=REF (one '=' and a value) also names the
// destination itself; "--push REF" with a space is parsed as --push plus a
// positional argument, as by buildx.
type pushFlag struct {
	set bool
	ref string
}

func (p *pushFlag) String() string   { return p.ref }
func (p *pushFlag) IsBoolFlag() bool { return true }
func (p *pushFlag) Set(v string) error {
	if v == "" {
		return errors.New("--push= needs a value: write --push, or --push=REF")
	}
	if b, err := strconv.ParseBool(v); err == nil { // true, false, 1, 0, t, f, ...
		p.set, p.ref = b, ""
		return nil
	}
	p.set, p.ref = true, v
	return nil
}

// attestFlag is --provenance / --sbom: buildx attestations. ctrsp writes none,
// so false (also "0", ...) is accepted and anything else is refused (D-077).
type attestFlag struct {
	set, on bool
	val     string
}

func (a *attestFlag) String() string   { return a.val }
func (a *attestFlag) IsBoolFlag() bool { return true }
func (a *attestFlag) Set(v string) error {
	a.set, a.val = true, v
	if b, err := strconv.ParseBool(v); err == nil {
		a.on = b
	} else {
		a.on = true // mode=max, generator=..., or another option: an attestation is asked for
	}
	return nil
}

// noEffectFlags are docker build flags that ctrsp accepts although they change
// nothing, with the reason; a build that uses one prints one note (D-077).
var noEffectFlags = map[string]string{
	"network": "no RUN", "add-host": "no RUN", "shm-size": "no RUN", "ulimit": "no RUN", "cgroup-parent": "no RUN",
	"security-opt": "no RUN", "allow": "no RUN", "cache-from": "no build cache", "cache-to": "no build cache, nothing is exported",
	"builder": "no builders",
}

// silentFlags are accepted without a note: what they ask for already holds
// (no intermediate containers, no cache, no context upload).
var silentFlags = []string{"rm", "force-rm", "compress", "no-cache-filter"}

const usage = `usage: ctrsp <command> [flags]

commands:
  check     parse and validate a Dockerfile (no build, no network)
  build     build an image from a Dockerfile (file operations + metadata)
  version   print the version, commit and Go and go-containerregistry versions;
            --check also asks whether a newer release exists
  telemetry on|off|show  opt-in anonymous usage reports (off by default; CTRSP_TELEMETRY=0 disables)
  login     save registry credentials (as docker login; password from stdin)
  logout    remove saved registry credentials
  feedback  print the discussion page; feedback --attach FILE sends a Dockerfile after asking

Run "ctrsp <command> -h" (or "ctrsp help <command>") for the flags of a command.

exit codes: 0 ok, 1 invalid Dockerfile or failed build, 2 usage/I-O error, 3 reserved
`

const commonFlags = `  -f, --file FILE     Dockerfile path (default "Dockerfile"; "-" reads stdin)
  --build-arg K[=V]   set an ARG value (repeatable; K alone takes $K from the environment)
  --target NAME       use the stage NAME (FROM ... AS NAME) instead of the last one
  --platform P[,P2]   os/arch[/variant]: selects the base image platform and sets the
                      BUILDPLATFORM/TARGETPLATFORM ARGs; several platforms build one image
                      each and write one OCI image index (build: not with -o type=docker)
  --strict            require every external FROM image to be pinned by digest
  --build-context NAME=VALUE  a named context for FROM NAME and COPY --from=NAME
                      (repeatable; replaces a stage or image of that name): a
                      directory, docker-image://REF or oci-layout://DIR[@sha256:...]
`

const checkUsage = `usage: ctrsp check [flags]

Parses and validates a Dockerfile without building it. Build flags are refused.

flags:
` + commonFlags

const buildUsage = `usage: ctrsp build [flags] [CONTEXT]

Builds an image. CONTEXT is the build context directory; without -f the
Dockerfile is CONTEXT/Dockerfile, as docker build. Without CONTEXT (and -C) the
context is the Dockerfile's directory (required with -f -). Flags may come
before or after CONTEXT.

flags:
` + commonFlags + `
output (exactly one of --layout, --push, -o):
  --layout DIR        write an OCI layout directory
  -o, --output type=oci,dest=DIR   same as --layout DIR
  -o, --output type=docker,dest=FILE  write a docker-load tarball (docker load -i FILE)
  -o, --output type=local,dest=DIR   write the image's files into DIR (no image)
  -o, --output type=tar,dest=FILE    the same files as one tar file (not an image;
                      until D-082 type=tar was the docker-load tarball)
  -o, --output type=registry[,name=REF]  same as --push (with name=: --push=REF)
  --push              push to the registry under every -t name, as docker buildx
  --push=REF          push to REF (and to every -t name); --push=false is no push
  -t, --tag REF       name the image (repeatable): pushed with --push, an index
                      annotation with --layout, RepoTags with -o type=docker
  --insecure          allow a plain-HTTP registry
  --iidfile FILE      write the image manifest digest (also printed on stdout) to FILE;
                      not the config digest classic docker writes, so after docker load
                      use a -t name, not $(cat FILE)
  --metadata-file FILE  write JSON metadata (containerimage.digest,
                      containerimage.config.digest, image.name), as buildx
  --label K=V         set an image label (repeatable; overrides a Dockerfile LABEL)
  --annotation [manifest|index:]K=V  add an OCI annotation to the image manifest
                      (default) or to the image index (several platforms only)

behaviour:
  -C DIR              build context (same as the CONTEXT argument)
  --no-inspect-base   never read base layers (no download; WORKDIR/parent directory
                      entries over a registry base are then not Docker-identical)
  --no-base-index     do not read or write the local base-layer index
  --unknown-user UID  a COPY/ADD --chown user name that is not in the image's
                      /etc/passwd becomes UID, with a warning (default: error;
                      1-4294967294, never 0; not with --strict)
  --unknown-group GID|primary  the same for a group name not in /etc/group:
                      GID, or the user's primary group as Docker does
  --normalize-modes   COPY stores 0644/0755 (0755 dirs) instead of source modes
  --onbuild MODE      inherited ONBUILD triggers: apply (default), env (apply only
                      ENV triggers), ignore (discard all); discarded triggers warn
  -q, --quiet         no informational notes (the digest is still printed)
  --progress MODE     accepted for docker build compatibility (auto, plain, tty,
                      rawjson, quiet): ctrsp has no progress display; quiet is --quiet
  --pull, --no-cache  accepted for docker build compatibility; they change nothing:
                      ctrsp keeps no images and no build cache, every build resolves
                      its bases in the registry
  --check, --call=check  validate the Dockerfile as "ctrsp check" does instead of
                      building (output flags are then ignored, with a note)
  --provenance[=true|mode=min|mode=max]  attach SLSA v1 provenance, as buildx
                      (off by default; the output becomes an image index; max adds
                      the build args); --provenance=false and --sbom=false accepted
  accepted, no effect, one note: --network, --add-host, --shm-size, --ulimit,
                      --cgroup-parent, --security-opt, --allow (no RUN), --cache-from,
                      --cache-to (no build cache), --builder (no builders)
  accepted, no effect, no note: --rm, --force-rm, --compress, --no-cache-filter
  (refused: --load, --secret, --ssh, --attest, --sbom other than false)

environment: CTRSP_CACHE_DIR (base-layer index), SOURCE_DATE_EPOCH,
  CTRSP_ADD_MAX_BYTES, CTRSP_FETCH_CACHE_MAX_LAYER_BYTES, CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES

exit codes: 0 ok, 1 invalid Dockerfile or failed build, 2 usage/I-O error, 3 reserved
`

// buildOnlyFlags are refused by check: it reads the Dockerfile only.
var buildOnlyFlags = map[string]bool{
	"C": true, "layout": true, "push": true, "o": true, "output": true, "t": true, "tag": true,
	"insecure": true, "iidfile": true, "metadata-file": true, "label": true, "inspect-base": true,
	"no-inspect-base": true, "no-base-index": true, "normalize-modes": true, "quiet": true,
	"onbuild": true, "ignore-onbuild": true, "ignore-onbuild-without-env": true, "pull": true, "no-cache": true,
	"q": true, "progress": true, "check": true, "call": true, "provenance": true, "sbom": true,
	"network": true, "add-host": true, "shm-size": true, "ulimit": true, "cgroup-parent": true, "security-opt": true,
	"allow": true, "cache-from": true, "cache-to": true, "builder": true, "rm": true, "force-rm": true, "compress": true,
	"no-cache-filter": true, "annotation": true, "unknown-user": true, "unknown-group": true,
}

// refusedFlags are docker build flags ctrsp does not support, with the reason.
var refusedFlags = map[string]string{
	"secret": "secrets are only readable by RUN, and ctrsp has no RUN",
	"ssh":    "SSH agent forwarding is only usable by RUN, and ctrsp has no RUN",
	"attest": "ctrsp writes no attestations; --provenance=false and --sbom=false are accepted",
	"load":   "ctrsp has no daemon to load into; use -o type=docker,dest=FILE and docker load -i FILE, or -t REF --push and docker pull",
}

// stdin is the input for -f - (a variable for tests).
var stdin io.Reader = os.Stdin

// parseInterleaved parses args with fs and collects positional arguments,
// so flags may follow them (ctrsp build . -t x), as docker build. After "--"
// everything is positional.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...), nil
		}
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func runCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		if len(args) > 1 {
			switch args[1] {
			case "check":
				fmt.Fprint(stdout, checkUsage)
				return exitOK
			case "build":
				fmt.Fprint(stdout, buildUsage)
				return exitOK
			case "login", "logout":
				fmt.Fprint(stdout, loginUsage)
				return exitOK
			case "version":
				fmt.Fprint(stdout, versionUsage)
				return exitOK
			}
			fmt.Fprintf(stderr, "ctrsp help: unknown command %q\n\n%s", args[1], usage)
			return exitUsage
		}
		fmt.Fprint(stdout, usage)
		return exitOK
	case "version", "--version":
		return versionCmd(args[1:], stdout, stderr)
	case "telemetry":
		return telemetryCmd(args[1:], stdout, stderr)
	case "feedback":
		return feedbackCmd(args[1:], stdout, stderr)
	case "login":
		return loginCmd(args[1:], stdout, stderr)
	case "logout":
		return logoutCmd(args[1:], stdout, stderr)
	case "check", "build":
	default:
		fmt.Fprintf(stderr, "ctrsp: unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
	cmd := args[0]
	cmdUsage := checkUsage
	if cmd == "build" {
		cmdUsage = buildUsage
	}
	fs := flag.NewFlagSet("ctrsp "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {} // -h prints cmdUsage below; a bad flag gets a one-line hint
	file := fs.String("f", "Dockerfile", "Dockerfile path")
	fs.StringVar(file, "file", "Dockerfile", "Dockerfile path")
	strict := fs.Bool("strict", false, "require digest-pinned FROM")
	platform := fs.String("platform", "", "platform")
	ctxFlag := fs.String("C", "", "build context directory (default: the Dockerfile's directory)")
	layoutDir := fs.String("layout", "", "build: write the image into this OCI layout directory")
	var push pushFlag
	fs.Var(&push, "push", "build: push the image to every -t name (or --push=REF)")
	insecure := fs.Bool("insecure", false, "build: allow plain HTTP registries")
	normModes := fs.Bool("normalize-modes", false, "build: store COPY files as 0644/0755 and directories as 0755 instead of the source modes")
	noInspect := fs.Bool("no-inspect-base", false, "build: do not read base layers")
	// --inspect-base: the default since D-048; accepted (not in the help) for old scripts and the gate harness
	inspect := fs.Bool("inspect-base", false, "build: no-op since D-048")
	unknownUser := fs.String("unknown-user", "", "build: uid for a --chown user name that is not found (warns)")
	unknownGroup := fs.String("unknown-group", "", "build: gid or 'primary' for a --chown group name that is not found (warns)")
	noIndex := fs.Bool("no-base-index", false, "build: do not read or write the local base-layer index")
	quiet := fs.Bool("quiet", false, "build: do not print informational notes")
	fs.BoolVar(quiet, "q", false, "build: same as --quiet")
	// --progress: ctrsp prints no progress display; the value is checked, "quiet" is --quiet
	progress := fs.String("progress", "", "build: accepted for docker build compatibility")
	fs.Bool("load", false, "build: refused (no daemon)")
	onbuild := fs.String("onbuild", "", "build: inherited ONBUILD triggers: apply, env or ignore")
	// the pre-D-073 spellings of --onbuild=ignore and --onbuild=env, accepted, not in the help
	ignoreOnbuild := fs.Bool("ignore-onbuild", false, "build: same as --onbuild=ignore")
	envOnlyOnbuild := fs.Bool("ignore-onbuild-without-env", false, "build: same as --onbuild=env")
	fs.Bool("pull", false, "build: accepted for docker build compatibility; no effect")
	fs.Bool("no-cache", false, "build: accepted for docker build compatibility; no effect")
	var refused stringList
	for n := range refusedFlags {
		if n != "load" { // --load is a boolean, registered above
			fs.Var(&refused, n, "not supported")
		}
	}
	var provenance, sbom attestFlag
	fs.Var(&provenance, "provenance", "build: only false is accepted (no attestations)")
	fs.Var(&sbom, "sbom", "build: only false is accepted (no attestations)")
	checkFlag := fs.Bool("check", false, "build: validate instead of building, as ctrsp check")
	call := fs.String("call", "", "build: build (default) or check")
	var noEffect stringList
	for n := range noEffectFlags {
		fs.Var(&noEffect, n, "accepted, no effect")
	}
	for _, n := range silentFlags {
		if n == "no-cache-filter" {
			fs.Var(&noEffect, n, "accepted, no effect")
		} else {
			fs.Bool(n, false, "accepted, no effect")
		}
	}
	var ctxSpecs stringList
	fs.Var(&ctxSpecs, "build-context", "NAME=VALUE: a named context (directory, docker-image://REF, oci-layout://DIR[@sha256:...])")
	bargs := buildArgs{}
	fs.Var(bargs, "build-arg", "ARG value K=V")
	target := fs.String("target", "", "output stage name (default: the last stage)")
	iidFile := fs.String("iidfile", "", "build: write the image (manifest) digest to this file")
	metaFile := fs.String("metadata-file", "", "build: write build result metadata (JSON) to this file")
	var outSpecs stringList
	fs.Var(&outSpecs, "o", "build: output type=docker|oci|local|tar,dest=PATH or type=registry")
	fs.Var(&outSpecs, "output", "build: output type=docker|oci|local|tar,dest=PATH or type=registry")
	var annots stringList
	fs.Var(&annots, "annotation", "build: add an OCI annotation [manifest|index:]KEY=VALUE (repeatable)")
	labels := labelArgs{}
	fs.Var(labels, "label", "build: set an image label K=V (repeatable; overrides LABEL)")
	var tags stringList
	fs.Var(&tags, "t", "build: name the image REF (repeatable)")
	fs.Var(&tags, "tag", "build: name the image REF (repeatable)")
	pos, err := parseInterleaved(fs, args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, cmdUsage)
			return exitOK
		}
		fmt.Fprintf(stderr, "run 'ctrsp %s -h' for the flags\n", cmd)
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	rec.setFlags(set)
	for _, n := range []string{"secret", "ssh", "load", "attest"} {
		if set[n] {
			fmt.Fprintf(stderr, "ctrsp %s: --%s is not supported: %s\n", cmd, n, refusedFlags[n])
			return exitUsage
		}
	}
	for _, a := range []struct {
		n string
		f *attestFlag
	}{{"sbom", &sbom}} {
		if a.f.set && a.f.on {
			hint := ""
			if a.f.val == "true" { // also the bare flag: "--provenance false" with a space is the flag plus an argument
				hint = " (with a space, \"--" + a.n + " false\" is read as --" + a.n + " and an argument; write --" + a.n + "=false)"
			}
			fmt.Fprintf(stderr, "ctrsp %s: --%s=%s is not supported: ctrsp writes no SBOM; --%s=false is accepted%s\n", cmd, a.n, a.f.val, a.n, hint)
			return exitUsage
		}
	}
	provMode, err := provenanceMode(provenance)
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp %s: --provenance %v\n", cmd, err)
		return exitUsage
	}
	if provenance.set && provenance.val == "true" {
		for _, p := range pos { // "--provenance false" with a space: the flag (true) and an argument
			if p == "false" || p == "true" {
				fmt.Fprintf(stderr, "ctrsp %s: \"--provenance %s\" is read as --provenance and an argument %q; write --provenance=%s\n", cmd, p, p, p)
				return exitUsage
			}
		}
	}
	switch *call {
	case "", "build", "check":
	default:
		fmt.Fprintf(stderr, "ctrsp %s: --call %q is not supported (build or check)\n", cmd, *call)
		return exitUsage
	}
	if *checkFlag && *call == "build" {
		fmt.Fprintf(stderr, "ctrsp %s: --check and --call=build contradict each other; give one\n", cmd)
		return exitUsage
	}
	buildCheck := cmd == "build" && (*checkFlag || *call == "check")
	if cmd == "check" {
		var names []string
		for n := range buildOnlyFlags {
			names = append(names, n)
		}
		sort.Strings(names) // the first one given, in a fixed order
		for _, n := range names {
			if set[n] {
				dash := "--"
				if len(n) == 1 {
					dash = "-"
				}
				fmt.Fprintf(stderr, "ctrsp check: %s%s is a build flag; check reads only the Dockerfile (no base images, no context)\n", dash, n)
				return exitUsage
			}
		}
		if len(pos) > 0 {
			fmt.Fprintf(stderr, "ctrsp check: unexpected argument %q (check takes no context; use -f to name the Dockerfile)\n", pos[0])
			return exitUsage
		}
	}
	var tarFile, ociDir, fsTar, fsDir string
	pushFromOutput := false // the push comes from -o type=registry, not from --push
	if len(outSpecs) > 1 {
		fmt.Fprintf(stderr, "ctrsp %s: -o given %d times; give exactly one output\n", cmd, len(outSpecs))
		return exitUsage
	}
	if len(outSpecs) == 1 {
		o, err := parseOutput(outSpecs[0])
		if err != nil {
			fmt.Fprintf(stderr, "ctrsp %s: -o %q: %v\n", cmd, outSpecs[0], err)
			return exitUsage
		}
		tarFile, ociDir, fsTar, fsDir = o.tarFile, o.ociDir, o.fsTar, o.fsDir
		if o.registry { // -o type=registry[,name=REF] is --push[=REF], as buildx
			if set["push"] {
				fmt.Fprintln(stderr, "ctrsp build: --push and -o type=registry are the same output; give one")
				return exitUsage
			}
			if *layoutDir != "" {
				fmt.Fprintln(stderr, "ctrsp build: --layout and -o type=registry are two outputs; give exactly one")
				return exitUsage
			}
			if o.name != "" && len(tags) > 0 {
				// docker buildx 0.30.1 pushes only the -t names and silently ignores name= (checked 2026-11-18)
				fmt.Fprintln(stderr, "ctrsp build: -o type=registry,name=REF with -t: docker buildx pushes only the -t names and ignores name=; give one of them (or use --push=REF with -t to push to all)")
				return exitUsage
			}
			push.set, push.ref, pushFromOutput = true, o.name, true
		}
	}
	if *progress != "" {
		switch *progress {
		case "auto":
		case "plain", "tty", "rawjson":
			if *quiet { // as buildx: "progress=plain and quiet cannot be used together"
				fmt.Fprintf(stderr, "ctrsp build: --progress=%s and -q/--quiet cannot be used together (as docker buildx)\n", *progress)
				return exitUsage
			}
		case "quiet":
			*quiet = true
		default:
			fmt.Fprintf(stderr, "ctrsp build: --progress %q: want auto, plain, tty, rawjson or quiet\n", *progress)
			return exitUsage
		}
	}
	pushHint := ""
	if push.set && push.ref == "" && !pushFromOutput {
		pushHint = " (--push takes no value since D-073: write --push=REF, or -t REF --push)"
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "ctrsp build: unexpected argument %q: give one CONTEXT directory%s\n", pos[1], pushHint)
		return exitUsage
	}
	ctxDir := *ctxFlag
	if len(pos) == 1 {
		if pos[0] == "-" {
			fmt.Fprintln(stderr, "ctrsp build: a build context from stdin (\"-\") is not supported; give a directory (the Dockerfile may come from stdin with -f -)")
			return exitUsage
		}
		if ctxDir != "" && filepath.Clean(ctxDir) != filepath.Clean(pos[0]) {
			fmt.Fprintf(stderr, "ctrsp build: -C %q and the CONTEXT argument %q disagree; give one%s\n", ctxDir, pos[0], pushHint)
			return exitUsage
		}
		ctxDir = pos[0]
	}
	// As docker build: with a context and no -f, the Dockerfile is CONTEXT/Dockerfile.
	ctxDir = physicalDir(ctxDir)
	if ctxDir != "" && !set["f"] && !set["file"] {
		*file = filepath.Join(ctxDir, "Dockerfile")
	}
	if push.set && push.ref == "" && len(tags) == 0 {
		what := "--push"
		if pushFromOutput {
			what = "-o type=registry"
		}
		fmt.Fprintf(stderr, "ctrsp build: %s needs a -t REF to push to%s\n", what, pushHint)
		return exitUsage
	}
	// --onbuild, with the old flags as its aliases
	obMode := *onbuild
	switch obMode {
	case "", "apply", "env", "ignore":
	default:
		fmt.Fprintf(stderr, "ctrsp build: --onbuild %q: want apply, env or ignore\n", obMode)
		return exitUsage
	}
	given := 0
	for _, n := range []string{"onbuild", "ignore-onbuild", "ignore-onbuild-without-env"} {
		if set[n] {
			given++
		}
	}
	if given > 1 {
		fmt.Fprintln(stderr, "--onbuild, --ignore-onbuild and --ignore-onbuild-without-env exclude each other; give one --onbuild")
		return exitUsage
	}
	if *ignoreOnbuild {
		obMode = "ignore"
	}
	if *envOnlyOnbuild {
		obMode = "env"
	}

	contexts, err := parseBuildContexts(ctxSpecs)
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp %s: --build-context: %v\n", cmd, err)
		return exitUsage
	}
	manifestAnn, indexAnn, err := parseAnnotations(annots)
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp %s: --annotation: %v\n", cmd, err)
		return exitUsage
	}
	dropOwn := dropOwnAnnotations(manifestAnn)
	for _, t := range tags {
		if _, err := name.ParseReference(t); err != nil {
			fmt.Fprintf(stderr, "ctrsp %s: -t %q: %v\n", cmd, t, err)
			return exitUsage
		}
	}
	// push targets: --push=REF first, then every -t name (Docker pushes all tags)
	var pushRef string
	var pushTo []string
	if push.set {
		pushRef = push.ref
		if pushRef == "" {
			pushRef = tags[0]
		}
		pushTo = outputNames(pushRef, tags)
	}

	// The Dockerfile: a file, or stdin with -f -. ignoreBase is the path
	// whose <path>.dockerignore is tried before CONTEXT/.dockerignore.
	ignoreBase := *file
	var source []byte
	if *file == "-" {
		if cmd == "build" && ctxDir == "" {
			fmt.Fprintln(stderr, "ctrsp build: -f - reads the Dockerfile from stdin; give the CONTEXT directory too (ctrsp build -f - DIR)")
			return exitUsage
		}
		*file, ignoreBase = "stdin", ""
		if source, err = io.ReadAll(stdin); err != nil {
			fmt.Fprintln(stderr, "ctrsp: reading the Dockerfile from stdin:", err)
			return exitUsage
		}
	} else {
		f, err := os.Open(*file)
		if err != nil {
			fmt.Fprintf(stderr, "ctrsp %s: %v\n", cmd, err)
			return exitUsage
		}
		source, err = io.ReadAll(f)
		f.Close()
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp:", err)
			return exitUsage
		}
	}
	rec.source, rec.file = source, *file
	if cmd == "build" {
		if ctxDir == "" {
			ctxDir = dirOfFile(*file)
		}
		if st, err := os.Stat(ctxDir); err != nil || !st.IsDir() {
			fmt.Fprintf(stderr, "ctrsp build: context %q is not a directory%s\n", ctxDir, pushHint)
			return exitUsage
		}
	}
	if !*quiet && cmd == "build" {
		var used []string
		for n := range noEffectFlags {
			if set[n] {
				used = append(used, "--"+n+" ("+noEffectFlags[n]+")")
			}
		}
		sort.Strings(used)
		if len(used) > 0 {
			fmt.Fprintf(stderr, "ctrsp: note: accepted for docker build compatibility, no effect in ctrsp: %s\n", strings.Join(used, ", "))
		}
	}
	if buildCheck {
		// docker build --check / --call=check: validate, build nothing (D-077)
		var ignored []string
		for _, n := range []string{"layout", "push", "o", "output", "t", "tag", "iidfile", "metadata-file", "label"} {
			if set[n] {
				if len(n) == 1 {
					ignored = append(ignored, "-"+n)
				} else {
					ignored = append(ignored, "--"+n)
				}
			}
		}
		if len(ignored) > 0 && !*quiet {
			fmt.Fprintf(stderr, "ctrsp: note: --check builds nothing; ignored: %s\n", strings.Join(ignored, ", "))
		}
		cmd = "check"
	}
	platforms, err := parsePlatforms(*platform)
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp %s: --platform: %v\n", cmd, err)
		return exitUsage
	}
	if cmd == "build" { // before the build: annotations need an image output, index: an image index
		if len(manifestAnn)+len(indexAnn) > 0 && (tarFile != "" || fsTar != "" || fsDir != "") {
			fmt.Fprintln(stderr, "ctrsp build: --annotation needs an OCI image output (--layout, -o type=oci, --push, -o type=registry); -o type=docker, local and tar cannot carry it")
			return exitUsage
		}
		if provMode != "" && (tarFile != "" || fsTar != "" || fsDir != "") {
			fmt.Fprintln(stderr, "ctrsp build: --provenance needs an OCI image index output (--layout, -o type=oci, --push, -o type=registry); -o type=docker cannot hold one (as buildx), and type=local/tar (a provenance.json file in buildx) is not supported yet")
			return exitUsage
		}
		if len(indexAnn) > 0 && len(platforms) < 2 {
			fmt.Fprintln(stderr, "ctrsp build: --annotation index:... needs an image index, that is several --platform values; a single-platform build has none")
			return exitUsage
		}
	}
	outputs := 0
	for _, o := range []string{*layoutDir, pushRef, tarFile, ociDir, fsTar, fsDir} {
		if o != "" {
			outputs++
		}
	}
	invalidOutput := outputs != 1
	rec.output = outputType(cmd, *layoutDir, pushRef, tarFile, ociDir, fsTar, fsDir)
	if ociDir != "" {
		*layoutDir = ociDir // -o type=oci is --layout
	}
	if cmd == "build" && (fsTar != "" || fsDir != "") && len(tags) > 0 && !*quiet {
		fmt.Fprintln(stderr, "ctrsp: note: -o type=local/tar writes files, not an image: the -t names are not used")
	}
	if cmd == "build" && tarFile != "" && len(platforms) > 1 {
		fmt.Fprintln(stderr, "ctrsp build: -o type=docker holds one platform (docker load takes one image per name); use --layout or --push for several platforms")
		return exitUsage
	}
	// One plan and one image per platform, in --platform order. A single
	// platform (or none) keeps the single-image output of before.
	type built struct {
		plan *dockerfile.Plan
		img  v1.Image
		base BaseInfo
	}
	var results []built
	defer func() {
		for _, r := range results {
			if r.img != nil {
				image.Release(r.img) // temp layer files; remove after write/push
			}
		}
	}()
	defer image.ReleaseFetchCache() // temp files of the per-build layer cache, also after a failed build
	var unknown image.ChownFallback
	if *unknownUser != "" || *unknownGroup != "" {
		if *strict {
			fmt.Fprintln(stderr, "ctrsp build: --unknown-user/--unknown-group are not allowed with --strict: a strict build needs every --chown name to exist in the image")
			return exitUsage
		}
		if *unknownUser != "" {
			if unknown.User, err = image.ParseFallbackID(*unknownUser); err != nil {
				fmt.Fprintln(stderr, "ctrsp build: --unknown-user="+err.Error())
				return exitUsage
			}
		}
		if *unknownGroup == "primary" {
			unknown.GroupPrimary = true
		} else if *unknownGroup != "" {
			if unknown.Group, err = image.ParseFallbackID(*unknownGroup); err != nil {
				fmt.Fprintln(stderr, "ctrsp build: --unknown-group="+err.Error()+" or 'primary'")
				return exitUsage
			}
		}
	}
	nt := &notes{w: stderr, quiet: *quiet}
	if len(platforms) > 1 && usesBuildPlatform(string(source)) {
		fmt.Fprintf(stderr, "%s: warning: BUILDPLATFORM/BUILDOS/BUILDARCH/BUILDVARIANT are set to each target platform in ctrsp; "+
			"BuildKit sets them to the builder's platform, so a FROM --platform=$BUILDPLATFORM stage may differ from docker buildx (D-064)\n", *file)
	}
	if cmd != "build" || !(invalidOutput || (*inspect && *noInspect)) {
		rec.ready() // the one-time usage-report question, after all usage checks (telemetry.go)
	}
	for pi, plat := range platforms {
		parseOpts := dockerfile.Options{File: *file, BuildArgs: bargs, Platform: plat, Strict: *strict,
			IgnoreOnbuild: obMode == "ignore", IgnoreOnbuildWithoutEnv: obMode == "env",
			BuildContexts: contexts, ContextKey: contextKey}
		ropt := image.RemoteOptions{Platform: plat, Insecure: *insecure}
		var bases map[int]v1.Image
		var plan *dockerfile.Plan
		if cmd == "build" && (invalidOutput || (*inspect && *noInspect)) {
			// Preserve syntax-error precedence without fetching bases for bad usage.
			plan, err = dockerfile.ParseWithOptions(strings.NewReader(string(source)), parseOpts)
			if err == nil {
				if invalidOutput {
					fmt.Fprintln(stderr, "ctrsp build: give exactly one of --layout DIR, --push (with -t REF) or --push=REF, -o type=docker|oci|local|tar,dest=PATH or -o type=registry")
				} else {
					fmt.Fprintln(stderr, "ctrsp build: --inspect-base and --no-inspect-base exclude each other")
				}
				return exitUsage
			}
		} else if cmd == "build" {
			if *target != "" {
				// catch a --target typo offline, before any base image is fetched
				if p, perr := dockerfile.ParseWithOptions(strings.NewReader(string(source)), parseOpts); perr == nil && !hasStage(p, *target) {
					fmt.Fprintf(stderr, "ctrsp %s: --target: stage %q not found in %s (stages are matched by their AS name)\n", cmd, *target, *file)
					return exitUsage
				}
			}
			plan, bases, err = parseBuildPlan(string(source), parseOpts, ropt)
		} else {
			plan, err = dockerfile.ParseWithOptions(strings.NewReader(string(source)), parseOpts)
		}
		// warnings and unused build args are the same for every platform: print them once
		if plan != nil && pi == 0 {
			for _, w := range plan.Warnings {
				fmt.Fprintf(stderr, "%s:%d: warning: %s\n", *file, w.Pos.Line, w.Msg)
			}
		}
		if err != nil {
			if len(platforms) > 1 {
				fmt.Fprintf(stderr, "ctrsp %s: platform %s:\n", cmd, plat)
			}
			var l dockerfile.ErrorList
			if errors.As(err, &l) {
				rec.errs = l
				for _, e := range l {
					fmt.Fprintf(stderr, "%s\n", e)
					if e.Src != "" {
						fmt.Fprintf(stderr, "    | %s\n", e.Src)
					}
				}
				fmt.Fprintf(stderr, "%d error(s) in %s\n", len(l), *file)
				return exitInvalid
			}
			fmt.Fprintf(stderr, "ctrsp %s: %v\n", cmd, err)
			return exitUsage
		}
		if pi == 0 {
			for _, a := range plan.UnusedArgs {
				fmt.Fprintf(stderr, "%s: warning: --build-arg %s is not used by any ARG\n", *file, a)
			}
			var unused []string
			for k, bc := range contexts {
				if !plan.ContextsUsed[k] {
					unused = append(unused, bc.Name)
				}
			}
			sort.Strings(unused)
			for _, k := range unused {
				fmt.Fprintf(stderr, "%s: warning: --build-context %s is not used by any FROM or COPY --from\n", *file, k)
			}
		}
		if *target != "" && !hasStage(plan, *target) {
			fmt.Fprintf(stderr, "ctrsp %s: --target: stage %q not found in %s (stages are matched by their AS name)\n", cmd, *target, *file)
			return exitUsage
		}
		if cmd == "check" {
			results = append(results, built{plan: plan})
			continue
		}
		cdir := ctxDir
		ig, _, err := dockerfile.LoadIgnore(cdir, ignoreBase)
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitUsage
		}
		image.SetLayerIndexDir(layerIndexDir(*noIndex))
		var base BaseInfo
		img, err := buildImage(plan, cdir, ig, ropt, buildOpts{NormalizeModes: *normModes, NoInspectBase: *noInspect, InspectBase: *inspect, ExternalBases: bases, Target: *target, Notes: nt,
			Contexts: contexts, Remote: ropt, Unknown: unknown, Warn: stderr, Base: &base})
		if err != nil {
			if len(platforms) > 1 {
				fmt.Fprintf(stderr, "ctrsp build: platform %s: %v\n", plat, err)
			} else {
				fmt.Fprintln(stderr, "ctrsp build:", err)
			}
			return exitInvalid
		}
		results = append(results, built{plan: plan, img: img, base: base})
	}
	if cmd == "check" {
		plan := results[0].plan
		steps := 0
		for _, s := range plan.Stages {
			steps += len(s.Steps)
		}
		suffix := ""
		if len(platforms) > 1 {
			suffix = fmt.Sprintf(", %d platform(s)", len(platforms))
		}
		fmt.Fprintf(stdout, "%s: OK (%d stage(s), %d step(s)%s)\n", *file, len(plan.Stages), steps, suffix)
		return exitOK
	}
	// Push options: the platform only selects a child when reading an index, so the
	// first platform is as good as any for writing (WriteIndex ignores it).
	ropt := image.RemoteOptions{Platform: platforms[0], Insecure: *insecure}
	var ocis []v1.Image
	for _, r := range results {
		out := r.img
		if len(labels) > 0 { // command-line labels win over Dockerfile LABEL, as docker build
			if out, err = image.Mutate(r.img, image.ConfigChange{Labels: labels}); err != nil {
				fmt.Fprintln(stderr, "ctrsp build:", err)
				return exitInvalid
			}
		}
		oci, err := image.ToOCI(out) // push and layout both store OCI media types (D-026): one digest
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitInvalid
		}
		// ctrsp's own annotations first (D-141), so --annotation can override them
		oci = mutate.Annotations(oci, buildAnnotations(r.base, source, dropOwn)).(v1.Image)
		if len(manifestAnn) > 0 {
			oci = mutate.Annotations(oci, manifestAnn).(v1.Image)
		}
		ocis = append(ocis, oci)
	}
	var (
		d   v1.Hash
		cfg *v1.Hash
	)
	var stmts []image.Statement
	if provMode != "" {
		for i, oci := range ocis {
			st, err := provenanceStatement(oci, provInput{Mode: provMode, File: *file, Source: source, CtxDir: ctxDir,
				BuildArgs: bargs, Target: *target, Platform: platforms[i], Names: outputNames(pushRef, tags),
				Plan: results[i].plan, Contexts: contexts,
				Remote: image.RemoteOptions{Platform: platforms[i], Insecure: *insecure}, CtrspVersion: versionShort()})
			if err != nil {
				fmt.Fprintln(stderr, "ctrsp build:", err)
				return exitInvalid
			}
			stmts = append(stmts, st)
		}
	}
	if len(platforms) > 1 || provMode != "" { // an index; with --provenance also for one platform, as buildx
		idx, err := image.NewIndexWithAttestations(ocis, stmts)
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitInvalid
		}
		if len(indexAnn) > 0 {
			idx = mutate.Annotations(idx, indexAnn).(v1.ImageIndex)
		}
		switch {
		case fsDir != "":
			for i, oci := range ocis {
				var st image.ExportStats
				pd := platformDir(platforms[i])
				st, err = image.WriteFilesystemDir(oci, filepath.Join(fsDir, pd), pd)
				if err != nil {
					break
				}
				skippedNote(stderr, *quiet, st)
			}
		case fsTar != "":
			var prefixes []string
			for _, p := range platforms {
				prefixes = append(prefixes, platformDir(p))
			}
			err = writeFSTar(fsTar, ocis, prefixes)
		case *layoutDir != "":
			err = image.WriteLayoutIndex(idx, *layoutDir, tags...)
		default:
			for _, ref := range pushTo {
				if err = image.PushIndex(idx, ref, ropt); err != nil {
					break
				}
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitUsage
		}
		if d, err = idx.Digest(); err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitUsage
		}
		if len(ocis) == 1 { // one platform with --provenance: the image still has one config
			c, err := ocis[0].ConfigName()
			if err != nil {
				fmt.Fprintln(stderr, "ctrsp build:", err)
				return exitUsage
			}
			cfg = &c
		}
	} else {
		oci := ocis[0]
		switch {
		case *layoutDir != "":
			err = image.WriteLayout(oci, *layoutDir, tags...)
		case tarFile != "":
			err = image.WriteTarball(oci, tarFile, tags...)
		case fsDir != "":
			var st image.ExportStats
			if st, err = image.WriteFilesystemDir(oci, fsDir, ""); err == nil {
				skippedNote(stderr, *quiet, st)
			}
		case fsTar != "":
			err = writeFSTar(fsTar, []v1.Image{oci}, nil)
		default:
			for _, ref := range pushTo {
				if err = image.Push(oci, ref, ropt); err != nil {
					break
				}
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitUsage
		}
		d, _ = oci.Digest()
		c, err := oci.ConfigName()
		if err != nil {
			fmt.Fprintln(stderr, "ctrsp build:", err)
			return exitUsage
		}
		cfg = &c
	}
	names := outputNames(pushRef, tags)
	if fsTar != "" || fsDir != "" {
		names = nil // a filesystem export has no image names (the -t note says they are not used)
	}
	if err := writeResultFiles(d, cfg, *iidFile, *metaFile, names); err != nil {
		fmt.Fprintln(stderr, "ctrsp build:", err)
		return exitUsage
	}
	fmt.Fprintln(stdout, d)
	return exitOK
}

// platformDir is the directory name of one platform in a multi-platform
// filesystem export, as buildx: "linux/arm64/v8" -> "linux_arm64_v8".
func platformDir(p string) string {
	if pp, err := v1.ParsePlatform(p); err == nil {
		p = pp.String()
	}
	return strings.ReplaceAll(p, "/", "_")
}

// writeFSTar writes the filesystem export of -o type=tar to path.
func writeFSTar(path string, imgs []v1.Image, prefixes []string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := image.WriteFilesystemTar(imgs, prefixes, f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// skippedNote says that a directory export left out device nodes and FIFOs.
func skippedNote(w io.Writer, quiet bool, st image.ExportStats) {
	if st.Skipped > 0 && !quiet {
		fmt.Fprintf(w, "ctrsp: note: -o type=local: %d device node(s)/FIFO(s) not written (creating them needs privileges)\n", st.Skipped)
	}
}

// contextKey is how --build-context names, FROM bases and COPY --from values
// are matched (D-086): as normalised image references, so that "alpine",
// "alpine:latest" and "docker.io/library/alpine:latest" are one name, as in
// BuildKit (probe T36). A value that is no valid reference (an upper-case
// name, say) is kept as it is and so matches no context, as in BuildKit, where
// "COPY --from=OTH" with a context "oth" and no such stage is an error (T37/T38).
func contextKey(s string) string {
	if r, err := name.ParseReference(s); err == nil {
		return r.Name()
	}
	return s
}

// parseBuildContexts reads --build-context NAME=VALUE values (D-086). NAME
// must be a lower-case image reference, as in BuildKit. VALUE is
// docker-image://REF, oci-layout://DIR[@sha256:...] or a local directory
// (relative to the working directory). Remote contexts (URLs, git) are refused:
// they would fetch at build time; so is target: (a bake feature).
func parseBuildContexts(vals []string) (map[string]dockerfile.BuildContext, error) {
	out := map[string]dockerfile.BuildContext{}
	for _, v := range vals {
		n, val, ok := strings.Cut(v, "=")
		if !ok || n == "" || val == "" {
			return nil, fmt.Errorf("%q: want NAME=VALUE", v)
		}
		if _, err := name.ParseReference(n); err != nil || n != strings.ToLower(n) {
			return nil, fmt.Errorf("%q: the name must be a lower-case image reference (as in BuildKit)", n)
		}
		key := contextKey(n)
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("%q given twice", n)
		}
		bc := dockerfile.BuildContext{Name: n}
		switch {
		case strings.HasPrefix(val, "docker-image://"):
			ref := strings.TrimPrefix(val, "docker-image://")
			if _, err := name.ParseReference(ref); err != nil {
				return nil, fmt.Errorf("%s: %v", n, err)
			}
			bc.Image = ref
		case strings.HasPrefix(val, "oci-layout://"):
			p, dig := strings.TrimPrefix(val, "oci-layout://"), ""
			if i := strings.LastIndex(p, "@sha256:"); i > 0 {
				p, dig = p[:i], p[i:]
			}
			abs, err := filepath.Abs(physicalDir(p))
			if err != nil {
				return nil, err
			}
			if st, err := os.Stat(filepath.Join(abs, "index.json")); err != nil || st.IsDir() {
				return nil, fmt.Errorf("%s: %q is not an OCI layout directory (no index.json; a :tag suffix is not supported, use @sha256:...)", n, p)
			}
			bc.Image = abs + dig
		case strings.HasPrefix(val, "target:"):
			return nil, fmt.Errorf("%s: target: contexts are a docker buildx bake feature, not supported", n)
		case strings.Contains(val, "://") || strings.HasPrefix(val, "git@"):
			return nil, fmt.Errorf("%s: remote contexts (%s) are not supported: they would fetch at build time; download the files and give a directory", n, val)
		default:
			abs, err := filepath.Abs(physicalDir(val))
			if err != nil {
				return nil, err
			}
			if st, err := os.Stat(abs); err != nil || !st.IsDir() {
				return nil, fmt.Errorf("%s: %q is not a directory", n, val)
			}
			bc.Dir = abs
		}
		out[key] = bc
	}
	return out, nil
}

// physicalDir resolves a directory path that contains ".." the way the OS (and
// Docker) does: symlinks are followed first, then "..". The filepath functions
// remove "link/.." as text, which can name another directory, so the
// Dockerfile, .dockerignore and the sources could come from different places.
// Any other path is returned as typed. Windows itself removes ".." as text.
func physicalDir(dir string) string {
	if runtime.GOOS == "windows" || !slices.Contains(strings.Split(dir, "/"), "..") {
		return dir
	}
	p := dir
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return dir
		}
		p = wd + "/" + p // not filepath.Join, which would remove "link/.."
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return dir // does not exist: the caller reports it with the path as typed
}

// dirOfFile is the directory of a Dockerfile path, see physicalDir.
func dirOfFile(file string) string {
	if i := strings.LastIndexByte(file, '/'); i > 0 {
		if d := physicalDir(file[:i]); d != file[:i] {
			return d
		}
	}
	return filepath.Dir(file)
}

// parseAnnotations reads --annotation values: [TYPE[,TYPE]:]KEY=VALUE with
// TYPE manifest (the default) or index, as buildx (D-082). Descriptor types
// and platform-qualified types ("manifest[linux/amd64]:") are refused.
func parseAnnotations(vals []string) (manifest, index map[string]string, err error) {
	for _, a := range vals {
		kv, val, ok := strings.Cut(a, "=")
		if !ok {
			return nil, nil, fmt.Errorf("%q: want [manifest|index:]KEY=VALUE", a)
		}
		types, key := "manifest", kv
		if t, k, ok := strings.Cut(kv, ":"); ok {
			types, key = t, k
		}
		if key == "" {
			return nil, nil, fmt.Errorf("%q: empty key", a)
		}
		for _, t := range strings.Split(types, ",") {
			var m *map[string]string
			switch t {
			case "manifest":
				m = &manifest
			case "index":
				m = &index
			default:
				return nil, nil, fmt.Errorf("%q: type %q is not supported (manifest or index)", a, t)
			}
			if *m == nil {
				*m = map[string]string{}
			}
			(*m)[key] = val
		}
	}
	return manifest, index, nil
}

// usesBuildPlatform reports whether a Dockerfile mentions one of the BUILD*
// platform ARGs (a plain text search: a false positive only adds a warning).
func usesBuildPlatform(src string) bool {
	for _, v := range []string{"BUILDPLATFORM", "BUILDOS", "BUILDARCH", "BUILDVARIANT"} {
		if strings.Contains(src, v) {
			return true
		}
	}
	return false
}

// parsePlatforms splits a --platform value: "" means one build with the
// default platform; "a,b" means one image per platform, in that order.
// Duplicates and malformed entries are errors.
func parsePlatforms(v string) ([]string, error) {
	if strings.TrimSpace(v) == "" {
		return []string{""}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("empty entry in %q", v)
		}
		pp, err := v1.ParsePlatform(p)
		if err != nil || pp.OS == "" || pp.Architecture == "" {
			return nil, fmt.Errorf("%q: want os/arch[/variant]", p)
		}
		if seen[pp.String()] {
			return nil, fmt.Errorf("%q given twice", p)
		}
		seen[pp.String()] = true
		out = append(out, p)
	}
	return out, nil
}

// hasStage reports whether plan has a stage named name (case-insensitive, as Docker).
func hasStage(plan *dockerfile.Plan, name string) bool {
	for _, st := range plan.Stages {
		if st.Name != "" && strings.EqualFold(st.Name, name) {
			return true
		}
	}
	return false
}

// layerIndexDir is the directory of the persistent base-layer index (D-052):
// $CTRSP_CACHE_DIR, else the user's cache directory plus "ctrsp". Empty (index
// off) with --no-base-index or when no cache directory is known.
func layerIndexDir(off bool) string {
	if off {
		return ""
	}
	if d := os.Getenv("CTRSP_CACHE_DIR"); d != "" {
		return d
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "ctrsp")
	}
	return ""
}
