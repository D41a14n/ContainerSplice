package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestWarningsPrintedEvenOnFailure(t *testing.T) {
	var out, errb bytes.Buffer
	if got := run([]string{"check", "-f", td("warn-and-error.Dockerfile")}, &out, &errb); got != 1 {
		t.Fatalf("exit %d", got)
	}
	s := errb.String()
	if !strings.Contains(s, ":2: warning: MAINTAINER is deprecated") || !strings.Contains(s, "RUN is not supported") {
		t.Errorf("stderr: %s", s)
	}
}
