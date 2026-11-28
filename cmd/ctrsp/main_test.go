package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func td(n string) string { return filepath.Join("..", "..", "testdata", "dockerfile", n) }

func TestRun(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"ok", []string{"check", "-f", td("basic.Dockerfile")}, 0, "OK (1 stage(s)", ""},
		{"ok build arg", []string{"check", "-f", td("basic.Dockerfile"), "--build-arg", "VERSION=2"}, 0, "OK", ""},
		{"unused build arg", []string{"check", "-f", td("multistage.Dockerfile"), "--build-arg", "X=1"}, 0, "OK", "--build-arg X is not used"},
		{"run", []string{"check", "-f", td("run-simple.Dockerfile")}, 1, "", "run-simple.Dockerfile:3:5: RUN is not supported"},
		{"run shows source", []string{"check", "-f", td("run-simple.Dockerfile")}, 1, "", "| RUN apk add"},
		{"strict", []string{"check", "--strict", "-f", td("run-simple.Dockerfile")}, 1, "", "1 error(s)"},
		{"strict ok", []string{"check", "--strict", "-f", td("multistage.Dockerfile")}, 0, "OK", ""},
		{"missing file", []string{"check", "-f", "nope"}, 2, "", "nope"},
		{"no args", nil, 2, "", "usage:"},
		{"bad cmd", []string{"frob"}, 2, "", "unknown command"},
		{"bad flag", []string{"check", "--zzz"}, 2, "", "zzz"},
		{"extra arg", []string{"check", "Dockerfile"}, 2, "", "unexpected argument"},
		{"help", []string{"help"}, 0, "usage:", ""},
		{"build needs output", []string{"build", "-f", td("basic.Dockerfile")}, 2, "", "give exactly one of --layout DIR"},
		{"build invalid", []string{"build", "-f", td("run-exec.Dockerfile")}, 1, "", "RUN is not supported"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			got := run(tc.args, &out, &errb)
			if got != tc.code {
				t.Errorf("exit %d want %d\nstderr: %s", got, tc.code, errb.String())
			}
			if !strings.Contains(out.String(), tc.stdout) || !strings.Contains(errb.String(), tc.stderr) {
				t.Errorf("stdout=%q stderr=%q", out.String(), errb.String())
			}
		})
	}
}
