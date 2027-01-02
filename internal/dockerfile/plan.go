// Package dockerfile parses the file-oriented subset of the Dockerfile language
// into a typed Plan. Parsing is delegated to BuildKit's Dockerfile parser
// (D-014) so syntax matches Docker 1:1; this package
// adds stage/ARG resolution, a v1 subset policy and located, classified errors.
package dockerfile

import "time"

// Pos locates a statement in the source. Line and EndLine are 1-based; Col is
// the 1-based column of the instruction keyword.
type Pos struct {
	Line    int
	EndLine int
	Col     int
}

// Plan is the parsed, variable-expanded form of one Dockerfile.
type Plan struct {
	File       string    // name used in error messages
	Syntax     string    // value of "# syntax=" directive, if any
	Escape     rune      // escape character ('\\' or '`')
	MetaArgs   []ArgStep // ARG instructions before the first FROM
	Stages     []Stage   // in file order; Stages[len-1] is the default target
	Warnings   []Warning // never fatal
	UnusedArgs []string  // build-args that no ARG consumed
	// ContextsUsed are the keys of Options.BuildContexts that a FROM or COPY
	// --from named (D-086).
	ContextsUsed map[string]bool
	meta         map[string]string // resolved global ARG values (for tests/debug)
}

// Stage is one FROM and the steps that follow it.
type Stage struct {
	Index     int
	Name      string // lower-cased AS name, "" if unnamed
	Base      string // expanded base reference (image ref, stage name or "scratch")
	BaseStage int    // index of the stage used as base, -1 for an external image/scratch
	Scratch   bool
	Platform  string // expanded --platform value, "" if none
	// Context is the --build-context key that replaced the FROM base (D-086),
	// "" if none. For an image context Base is the context's image; for a
	// directory ContextDir is set and the stage starts from scratch plus one
	// layer holding the directory's files.
	Context    string
	ContextDir string
	// ReplacesStage: the context replaced an earlier stage of the same name.
	// BuildKit then leaves WorkingDir unset for a directory context, where a
	// plain FROM <directory context> gets "/" (probe T34, D-086).
	ReplacesStage bool
	Pos           Pos
	Source        string // original FROM text
	Steps         []Step
	// InheritedOnBuild records all inherited triggers, including explicitly skipped ones.
	// They are consumed at this stage and must be cleared from its output image.
	InheritedOnBuild []string
	// OnbuildResolved is false when an external base was parsed without ResolveBase.
	OnbuildResolved bool
	// OnbuildSteps is the number of leading Steps that are inherited ONBUILD
	// triggers fired at FROM (they come before the stage's own instructions).
	OnbuildSteps int
}

// BaseMetadata is external configuration needed to expand a stage correctly.
// It contains no layers and never causes instructions to execute while parsing.
type BaseMetadata struct {
	Env     []string
	OnBuild []string
}

// Warning is a non-fatal diagnostic.
type Warning struct {
	Pos Pos
	Msg string
}

// Step is one typed, non-RUN instruction of a stage.
type Step interface {
	// Kind is the upper-case instruction name, e.g. "COPY".
	Kind() string
	// Position of the instruction.
	Position() Pos
	// Text is the original instruction source (unexpanded).
	Text() string
}

type base struct {
	pos  Pos
	text string
	kind string
}

func (b base) Kind() string  { return b.kind }
func (b base) Position() Pos { return b.pos }
func (b base) Text() string  { return b.text }

// KV is an ordered key/value pair.
type KV struct{ Key, Value string }

// InlineFile is a heredoc source of COPY/ADD (COPY <<EOF /dest).
type InlineFile struct {
	Name string // heredoc name; the file name when dest is a directory
	Data string
}

// FileOp holds what COPY and ADD share. Sources and Dest are variable-expanded.
type FileOp struct {
	Sources []string
	Inline  []InlineFile
	Dest    string
	Chown   string
	Chmod   string
	Link    bool
	Exclude []string
}

// CopyStep is COPY.
type CopyStep struct {
	base
	FileOp
	From      string // raw --from value ("" = build context)
	FromStage int    // stage index when From names a stage, else -1
	// FromImage is the image reference when From names neither an earlier
	// stage nor a --build-context: COPY --from=<image> (D-090).
	FromImage string
	// FromContext is the Options.BuildContexts key when From names a
	// --build-context (D-086); FromStage is then -1.
	FromContext string
	Parents     bool
}

// AddStep is ADD.
type AddStep struct {
	base
	FileOp
	Checksum string
	KeepGit  *bool
	Unpack   *bool
	// Remote lists sources that are http(s):// or git URLs. Non-empty only
	// when Options.AllowPlanned is set (otherwise Parse refuses them).
	Remote []string
}

type WorkdirStep struct {
	base
	Path string
}
type EnvStep struct {
	base
	Vars []KV
}
type LabelStep struct {
	base
	Labels []KV
}
type UserStep struct {
	base
	User string
}
type ExposeStep struct {
	base
	Ports []string // e.g. "80", "53/udp"
}
type EntrypointStep struct {
	base
	Cmd   []string
	Shell bool // shell form: runtime wraps Cmd in the image SHELL
}
type CmdStep struct {
	base
	Cmd   []string
	Shell bool
}
type VolumeStep struct {
	base
	Paths []string
}
type StopSignalStep struct {
	base
	Signal string
}

// ArgStep is ARG. Default is the expanded default value, nil when the ARG has
// none. Value is the effective value after applying build-args and global
// ARG inheritance; nil when the ARG ends up undefined.
type ArgStep struct {
	base
	Name    string
	Default *string
	Value   *string
}
type ShellStep struct {
	base
	Shell []string
}

// HealthcheckStep is HEALTHCHECK (metadata only; ContainerSplice never runs it).
type HealthcheckStep struct {
	base
	None          bool
	Test          []string      // as in the OCI/Docker config: ["CMD", ...] / ["CMD-SHELL", "..."]
	Interval      time.Duration // 0 = inherit
	Timeout       time.Duration
	StartPeriod   time.Duration
	StartInterval time.Duration
	Retries       int
}

// OnbuildStep keeps the trigger verbatim; it is image metadata, never executed.
type OnbuildStep struct {
	base
	Trigger string // e.g. "COPY . /app"
}
type MaintainerStep struct {
	base
	Name string
}

// BuildContext is one --build-context value (D-086): an image (a registry
// reference, or an OCI layout as image.Open accepts it) or a local directory.
type BuildContext struct {
	Name  string // as given on the command line, for messages
	Image string
	Dir   string
}
