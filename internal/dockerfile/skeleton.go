package dockerfile

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
)

// Skeleton is the shape of a Dockerfile with every value removed (D-112): the
// instructions in order with their flag names, values as placeholders, the
// stage count, and the error class of each refused instruction. It is what an
// opt-in usage report carries; it never holds a name, path, value or comment.
type Skeleton struct {
	Lines  []string `json:"lines"`
	Stages int      `json:"stages"`
}

// knownInstructions are the Dockerfile instruction names. Any other word in
// instruction position is user text and is reported only as "<unknown>".
var knownInstructions = map[string]bool{
	"from": true, "copy": true, "add": true, "workdir": true, "env": true, "label": true, "user": true,
	"expose": true, "entrypoint": true, "cmd": true, "volume": true, "stopsignal": true, "arg": true,
	"run": true, "shell": true, "healthcheck": true, "onbuild": true, "maintainer": true,
}

// knownFlags are the instruction flag names Docker defines. Any other flag name
// is user text and is reported only as "--<flag>".
var knownFlags = map[string]bool{
	"from": true, "chown": true, "chmod": true, "link": true, "exclude": true, "parents": true,
	"keep-git-dir": true, "checksum": true, "unpack": true, "platform": true, "mount": true,
	"network": true, "security": true, "interval": true, "timeout": true, "start-period": true,
	"start-interval": true, "retries": true, "device": true,
}

// MakeSkeleton builds the Skeleton of src. errs (may be nil) are the errors
// ParseWithOptions returned; an instruction on the line of an error is marked
// with its class. A file the parser cannot read gives one line "<unparsable>".
func MakeSkeleton(src []byte, errs ErrorList) Skeleton {
	var sk Skeleton
	res, err := parser.Parse(bytes.NewReader(src))
	if err != nil {
		sk.Lines = []string{"<unparsable> ! " + string(ClassSyntax)}
		return sk
	}
	byLine := map[int]Class{}
	for _, e := range errs {
		if e != nil && e.Line > 0 {
			if _, ok := byLine[e.Line]; !ok {
				byLine[e.Line] = e.Class
			}
		}
	}
	for _, n := range res.AST.Children {
		line := skelNode(n)
		if strings.EqualFold(n.Value, "from") {
			sk.Stages++
		}
		for l := n.StartLine; l <= n.EndLine; l++ {
			if c, ok := byLine[l]; ok {
				line += " ! " + string(c)
				break
			}
		}
		sk.Lines = append(sk.Lines, line)
	}
	return sk
}

func skelNode(n *parser.Node) string {
	ins := strings.ToLower(n.Value)
	if !knownInstructions[ins] {
		return "<unknown>"
	}
	parts := []string{strings.ToUpper(ins)}
	for _, f := range n.Flags {
		parts = append(parts, skelFlag(f))
	}
	var args []string
	for a := n.Next; a != nil; a = a.Next {
		args = append(args, a.Value)
	}
	json := n.Attributes["json"]
	switch ins {
	case "from":
		img := "<image>"
		if len(args) > 0 {
			switch {
			case strings.EqualFold(args[0], "scratch"):
				img = "scratch" // a keyword, not a name
			case strings.Contains(args[0], "@"):
				img = "<image>@<digest>"
			case strings.Contains(args[0], "$"):
				img = "<arg>"
			}
		}
		parts = append(parts, img)
		if len(args) >= 3 && strings.EqualFold(args[len(args)-2], "as") {
			parts = append(parts, "AS", "<name>")
		}
	case "copy", "add":
		if len(n.Heredocs) > 0 {
			parts = append(parts, "<heredoc>")
		}
		k := len(args) - len(n.Heredocs)
		for i := 0; i < k; i++ {
			if i == k-1 {
				parts = append(parts, "<dst>")
			} else {
				parts = append(parts, "<src>")
			}
		}
	case "env", "label", "arg":
		parts = append(parts, kvPlaceholders(n, ins)...)
	case "run", "cmd", "entrypoint", "shell":
		switch {
		case len(n.Heredocs) > 0:
			parts = append(parts, "<heredoc>")
		case json:
			parts = append(parts, "[<args>]")
		default:
			parts = append(parts, "<cmd>")
		}
	case "healthcheck":
		if len(args) > 0 && strings.EqualFold(args[0], "none") {
			parts = append(parts, "NONE")
		} else {
			parts = append(parts, "CMD", "<cmd>")
		}
	case "onbuild":
		if n.Next != nil && len(n.Next.Children) > 0 {
			parts = append(parts, skelNode(n.Next.Children[0]))
		} else {
			parts = append(parts, "<instruction>")
		}
	case "expose":
		parts = append(parts, repeat("<port>", len(args))...)
	case "volume":
		parts = append(parts, repeat("<path>", len(args))...)
	case "workdir":
		parts = append(parts, "<dir>")
	case "user":
		parts = append(parts, "<user>")
	case "stopsignal":
		parts = append(parts, "<signal>")
	case "maintainer":
		parts = append(parts, "<v>")
	}
	return strings.Join(parts, " ")
}

// skelFlag keeps a flag's name (if Docker defines it) and drops its value.
func skelFlag(f string) string {
	name, _, hasVal := strings.Cut(strings.TrimLeft(f, "-"), "=")
	name = strings.ToLower(name)
	if !knownFlags[name] {
		name = "<flag>"
	}
	if hasVal {
		return "--" + name + "=<v>"
	}
	return "--" + name
}

// kvPlaceholders gives ENV/LABEL/ARG pairs as <e1>=<v>, <l1>=<v>, <a1>[=<v>].
func kvPlaceholders(n *parser.Node, ins string) []string {
	cmd, err := instructions.ParseInstruction(n)
	if err != nil {
		return []string{"<args>"}
	}
	var out []string
	switch c := cmd.(type) {
	case *instructions.EnvCommand:
		for i := range c.Env {
			out = append(out, fmt.Sprintf("<e%d>=<v>", i+1))
		}
	case *instructions.LabelCommand:
		for i := range c.Labels {
			out = append(out, fmt.Sprintf("<l%d>=<v>", i+1))
		}
	case *instructions.ArgCommand:
		for i, a := range c.Args {
			p := fmt.Sprintf("<a%d>", i+1)
			if a.Value != nil {
				p += "=<v>"
			}
			out = append(out, p)
		}
	default:
		return []string{"<args>"}
	}
	return out
}

func repeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}
