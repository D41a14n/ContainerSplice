package dockerfile

import (
	"regexp"
	"strings"
	"testing"
)

// Every token of a skeleton must come from this fixed vocabulary: nothing the
// Dockerfile author wrote (names, paths, values, comments) can appear (D-112).
var skelToken = regexp.MustCompile(`^(` +
	`FROM|COPY|ADD|WORKDIR|ENV|LABEL|USER|EXPOSE|ENTRYPOINT|CMD|VOLUME|STOPSIGNAL|ARG|RUN|SHELL|HEALTHCHECK|ONBUILD|MAINTAINER|` +
	`AS|NONE|scratch|!|` +
	`syntax|run-not-supported|rejected|planned-not-in-v1|semantic|policy|` +
	`<(image|digest|arg|name|src|dst|heredoc|cmd|instruction|port|path|dir|user|signal|v|args|unknown|unparsable)>|` +
	`<image>@<digest>|\[<args>\]|<[ela][0-9]+>(=<v>)?|` +
	`--[a-z-]+(=<v>)?|--<flag>(=<v>)?` +
	`)$`)

func checkSkeleton(t *testing.T, src string, sk Skeleton) {
	t.Helper()
	for _, l := range sk.Lines {
		for _, tok := range strings.Fields(l) {
			if !skelToken.MatchString(tok) {
				t.Fatalf("skeleton token %q not in the vocabulary\nline: %s\nsrc: %q", tok, l, src)
			}
			if strings.HasPrefix(tok, "--") {
				n := strings.TrimSuffix(strings.TrimPrefix(tok, "--"), "=<v>")
				if n != "<flag>" && !knownFlags[n] {
					t.Fatalf("flag %q not a known flag name", tok)
				}
			}
		}
	}
}

func TestSkeleton(t *testing.T) {
	src := `# syntax=docker/dockerfile:1
# secret comment hunter2
ARG BASE=registry.example.com/team/secret-app
FROM registry.example.com/team/base@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef AS builder-secret
COPY --chown=alice:staff --chmod=0755 /srv/alice/private.key etc/ /opt/secret/
ENV PASSWORD=hunter2 TOKEN="abc def"
LABEL org.example.owner=alice
RUN curl https://internal.example.com/install.sh | sh
FROM scratch
COPY --from=builder-secret /opt/secret /opt
WORKDIR /srv/alice
USER alice
EXPOSE 8080/tcp 9090
ENTRYPOINT ["/opt/secret/app", "--password=hunter2"]
CMD serve --token=abc
FROBNICATE alice
COPY --mysecretflag=x a b
`
	_, err := ParseWithOptions(strings.NewReader(src), Options{})
	errs, _ := err.(ErrorList)
	sk := MakeSkeleton([]byte(src), errs)
	want := []string{
		"ARG <a1>=<v>",
		"FROM <image>@<digest> AS <name>",
		"COPY --chown=<v> --chmod=<v> <src> <src> <dst>",
		"ENV <e1>=<v> <e2>=<v>",
		"LABEL <l1>=<v>",
		"RUN <cmd> ! run-not-supported",
		"FROM scratch",
		"COPY --from=<v> <src> <dst>",
		"WORKDIR <dir>",
		"USER <user>",
		"EXPOSE <port> <port>",
		"ENTRYPOINT [<args>]",
		"CMD <cmd>",
	}
	if sk.Stages != 2 {
		t.Errorf("stages %d want 2", sk.Stages)
	}
	if len(sk.Lines) < len(want)+2 {
		t.Fatalf("lines %q", sk.Lines)
	}
	for i, w := range want {
		if sk.Lines[i] != w {
			t.Errorf("line %d: %q want %q", i, sk.Lines[i], w)
		}
	}
	if !strings.HasPrefix(sk.Lines[len(want)], "<unknown>") {
		t.Errorf("unknown instruction: %q", sk.Lines[len(want)])
	}
	if got := sk.Lines[len(want)+1]; !strings.HasPrefix(got, "COPY --<flag>=<v> <src> <dst>") {
		t.Errorf("unknown flag: %q", got)
	}
	checkSkeleton(t, src, sk)
	all := strings.Join(sk.Lines, "\n")
	for _, bad := range []string{"alice", "hunter2", "secret", "example", "sha256", "8080", "/opt", "abc", "frob", "syntax=", "docker/dockerfile"} {
		if strings.Contains(strings.ToLower(all), bad) {
			t.Errorf("skeleton leaks %q:\n%s", bad, all)
		}
	}
}

func TestSkeletonUnparsable(t *testing.T) {
	sk := MakeSkeleton([]byte("FROM a\nCOPY --chown=x\\\n"), nil)
	checkSkeleton(t, "", sk)
}

func FuzzSkeleton(f *testing.F) {
	for _, s := range []string{
		"FROM alpine\nCOPY a b\n",
		"FROM a@sha256:00 AS x\nENV A=1 B=2\nLABEL k=v\nARG X\nRUN echo hi\n",
		"FROM a\nCOPY <<EOF /x\nsecret\nEOF\n",
		"FROM a\nONBUILD COPY --chown=bob a b\nHEALTHCHECK --interval=5s CMD curl x\n",
		"FROM a\nSHELL [\"/bin/bash\"]\nVOLUME /data /x\nSTOPSIGNAL SIGTERM\nMAINTAINER bob\n",
		"FROM a\nADD --checksum=sha256:aa https://example.com/x /y\nCOPY --zzz-secret=q a b\nWHATEVER bob\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		_, err := ParseWithOptions(strings.NewReader(src), Options{})
		errs, _ := err.(ErrorList)
		checkSkeleton(t, src, MakeSkeleton([]byte(src), errs))
	})
}
