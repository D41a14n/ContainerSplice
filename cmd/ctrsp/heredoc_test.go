package main

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"containersplice.org/containersplice/internal/image"
)

type hdFile struct {
	hdr  tar.Header
	body string
}

// hdBuild runs "ctrsp build" on a Dockerfile (bytes, so CRLF and NUL are possible).
func hdBuild(t *testing.T, df string, files map[string]string, extra ...string) (code int, digest, stderr, layoutDir string) {
	t.Helper()
	ctx := t.TempDir()
	for n, c := range files {
		p := filepath.Join(ctx, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, extra...)
	var out, errb bytes.Buffer
	c := run(args, &out, &errb)
	return c, strings.TrimSpace(out.String()), errb.String(), lay
}

// hdLayer returns the entries of layer i as name -> file.
func hdLayer(t *testing.T, lay string, i int) map[string]hdFile {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := img.Layers()
	if i < 0 {
		i = len(ls) + i
	}
	rc, err := ls[i].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	out := map[string]hdFile{}
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = hdFile{*h, string(b)}
	}
}

type hdWant struct {
	body     string
	mode     int64
	uid, gid int
}

func TestHeredocCopy(t *testing.T) {
	const tab = "\t"
	tests := []struct {
		name string
		df   string
		want map[string]hdWant // regular files in the last layer
	}{
		{"unquoted expands ARG", "FROM scratch\nARG NAME=world\nCOPY <<EOF /etc/greeting\nhello $NAME\nEOF\n",
			map[string]hdWant{"etc/greeting": {"hello world\n", 0o644, 0, 0}}},
		{"unquoted expands ENV", "FROM scratch\nENV WHO=env\nCOPY <<EOF /etc/g\nhi ${WHO}!\nEOF\n",
			map[string]hdWant{"etc/g": {"hi env!\n", 0o644, 0, 0}}},
		{"unquoted undefined variable is empty", "FROM scratch\nCOPY <<EOF /g\n[$NOPE]\nEOF\n",
			map[string]hdWant{"g": {"[]\n", 0o644, 0, 0}}},
		{"single-quoted delimiter does not expand", "FROM scratch\nARG NAME=world\nCOPY <<'EOF' /etc/raw\nhello $NAME\nEOF\n",
			map[string]hdWant{"etc/raw": {"hello $NAME\n", 0o644, 0, 0}}},
		{"double-quoted delimiter does not expand", "FROM scratch\nARG NAME=world\nCOPY <<\"EOF\" /etc/raw\nhello $NAME ${NAME}\nEOF\n",
			map[string]hdWant{"etc/raw": {"hello $NAME ${NAME}\n", 0o644, 0, 0}}},
		{"quoted delimiter keeps backslashes and quotes", "FROM scratch\nCOPY <<'EOF' /s.sh\necho \"a\\nb\" 'c'\nEOF\n",
			map[string]hdWant{"s.sh": {"echo \"a\\nb\" 'c'\n", 0o644, 0, 0}}},
		{"dash strips leading tabs", "FROM scratch\nCOPY <<-EOF /t\n" + tab + "one\n" + tab + tab + "two\n  three\n" + tab + "EOF\n",
			map[string]hdWant{"t": {"one\ntwo\n  three\n", 0o644, 0, 0}}},
		{"without dash tabs stay", "FROM scratch\nCOPY <<EOF /t\n" + tab + "one\nEOF\n",
			map[string]hdWant{"t": {tab + "one\n", 0o644, 0, 0}}},
		{"empty heredoc", "FROM scratch\nCOPY <<EOF /empty\nEOF\n",
			map[string]hdWant{"empty": {"", 0o644, 0, 0}}},
		{"blank lines kept", "FROM scratch\nCOPY <<EOF /b\n\nx\n\n\nEOF\n",
			map[string]hdWant{"b": {"\nx\n\n\n", 0o644, 0, 0}}},
		{"no trailing newline cannot exist: body always ends with newline", "FROM scratch\nCOPY <<EOF /n\nx\nEOF\n",
			map[string]hdWant{"n": {"x\n", 0o644, 0, 0}}},
		{"CRLF Dockerfile keeps CRLF in the body", "FROM scratch\r\nCOPY <<EOF /crlf\r\nline1\r\nline2\r\nEOF\r\n",
			map[string]hdWant{"crlf": {"line1\r\nline2\r\n", 0o644, 0, 0}}},
		{"NUL byte in the body is kept", "FROM scratch\nCOPY <<'EOF' /nul\na\x00b\nEOF\n",
			map[string]hdWant{"nul": {"a\x00b\n", 0o644, 0, 0}}},
		{"directory destination: file named after the delimiter", "FROM scratch\nCOPY <<EOT /opt/dir/\ncontent\nEOT\n",
			map[string]hdWant{"opt/dir/EOT": {"content\n", 0o644, 0, 0}}},
		{"dot destination uses WORKDIR", "FROM scratch\nWORKDIR /w\nCOPY <<EOF .\nx\nEOF\n",
			map[string]hdWant{"w/EOF": {"x\n", 0o644, 0, 0}}},
		{"relative destination", "FROM scratch\nWORKDIR /w\nCOPY <<EOF sub/file\nx\nEOF\n",
			map[string]hdWant{"w/sub/file": {"x\n", 0o644, 0, 0}}},
		{"chmod and chown", "FROM scratch\nCOPY --chmod=0755 --chown=1000:2000 <<EOF /bin/run.sh\n#!/bin/sh\nEOF\n",
			map[string]hdWant{"bin/run.sh": {"#!/bin/sh\n", 0o755, 1000, 2000}}},
		{"chown uid only", "FROM scratch\nCOPY --chown=7 <<EOF /f\nx\nEOF\n",
			map[string]hdWant{"f": {"x\n", 0o644, 7, 7}}},
		{"chmod with special bits", "FROM scratch\nCOPY --chmod=4755 <<EOF /suid\nx\nEOF\n",
			map[string]hdWant{"suid": {"x\n", 0o4755, 0, 0}}},
		{"chmod 0600", "FROM scratch\nCOPY --chmod=600 <<EOF /secret\nx\nEOF\n",
			map[string]hdWant{"secret": {"x\n", 0o600, 0, 0}}},
		{"two heredocs into a directory", "FROM scratch\nCOPY <<A <<B /out/\nalpha\nA\nbeta\nB\n",
			map[string]hdWant{"out/A": {"alpha\n", 0o644, 0, 0}, "out/B": {"beta\n", 0o644, 0, 0}}},
		{"two heredocs, quoted and unquoted, with flags", "FROM scratch\nARG V=1\nCOPY --chmod=0755 --chown=1000:1000 <<A <<'B' /srv/app/bin/\nv=$V\nA\nv=$V\nB\n",
			map[string]hdWant{"srv/app/bin/A": {"v=1\n", 0o755, 1000, 1000}, "srv/app/bin/B": {"v=$V\n", 0o755, 1000, 1000}}},
		{"ADD heredoc behaves like COPY", "FROM scratch\nARG V=x\nADD --chmod=0640 <<EOF /etc/add.conf\nv=$V\nEOF\n",
			map[string]hdWant{"etc/add.conf": {"v=x\n", 0o640, 0, 0}}},
		{"heredoc in an earlier stage, copied with --from", "FROM scratch AS gen\nCOPY <<EOF /gen/file\nmade\nEOF\nFROM scratch\nCOPY --from=gen /gen/file /final\n",
			map[string]hdWant{"final": {"made\n", 0o644, 0, 0}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errs, lay := hdBuild(t, tc.df, nil)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			got := hdLayer(t, lay, -1)
			for n, w := range tc.want {
				g, ok := got[n]
				if !ok {
					t.Errorf("%s missing; layer has %v", n, hdNames(got))
					continue
				}
				if g.hdr.Typeflag != tar.TypeReg || g.body != w.body || g.hdr.Mode&0o7777 != w.mode || g.hdr.Uid != w.uid || g.hdr.Gid != w.gid {
					t.Errorf("%s: body %q mode %o owner %d:%d, want %q %o %d:%d", n, g.body, g.hdr.Mode, g.hdr.Uid, g.hdr.Gid, w.body, w.mode, w.uid, w.gid)
				}
			}
		})
	}
}

func hdNames(m map[string]hdFile) string {
	var n []string
	for k := range m {
		n = append(n, k)
	}
	return fmt.Sprint(n)
}

func TestHeredocEscapes(t *testing.T) {
	// Unquoted: a backslash-escaped dollar is a literal dollar, as in the Dockerfile reference.
	code, _, errs, lay := hdBuild(t, "FROM scratch\nARG N=v\nCOPY <<EOF /e\n\\$N $N\nEOF\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := hdLayer(t, lay, -1)["e"].body; got != "$N v\n" {
		t.Errorf("escaped dollar: %q", got)
	}
}

func TestHeredocRefusals(t *testing.T) {
	tests := map[string]string{
		"FROM scratch\nCOPY <<A <<B /not-a-dir\na\nA\nb\nB\n":       "several sources",
		"FROM scratch\nCOPY a.txt <<EOF /d/\nx\nEOF\n":              "mixes heredoc and file sources",
		"FROM scratch\nCOPY <<A <<A /d/\nx\nA\ny\nA\n":              "same file name",
		"FROM scratch\nCOPY <<a/b /d/\nx\na/b\n":                    "path separator",
		"FROM scratch\nCOPY <<'*.x' /d/\nx\n*.x\n":                  "wildcard",
		"FROM scratch\nCOPY --chown=bob <<EOF /f\nx\nEOF\n":         "numeric",
		"FROM scratch\nCOPY --exclude=*.x <<EOF /f\nx\nEOF\n":       "",
		"FROM scratch\nCOPY <<EOF /f\nnever ends\n":                 "unterminated",
		"FROM scratch\nCOPY --parents <<EOF /a/b\nx\nEOF\n":         "--parents",
		"FROM scratch\nCOPY --link --parents <<EOF /a/b/\nx\nEOF\n": "--parents",
		"FROM scratch\nCOPY <<EOF <<eof /d/\nx\nEOF\ny\neof\n":      "case-insensitively",
		"FROM scratch\nCOPY --from=0 <<EOF /f\nx\nEOF\n":            "",
		"FROM scratch\nRUN <<EOF\necho hi\nEOF\n":                   "RUN",
	}
	for df, want := range tests {
		code, _, errs, _ := hdBuild(t, df, map[string]string{"a.txt": "A"})
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %q (want %q)", df, code, errs, want)
		}
	}
}

func TestHeredocSizeLimit(t *testing.T) {
	old := maxHeredocBytes
	defer func() { maxHeredocBytes = old }()
	maxHeredocBytes = 1000
	body := strings.Repeat("x", 600) + "\n"
	code, _, errs, _ := hdBuild(t, "FROM scratch\nCOPY <<EOF /one\n"+body+"EOF\n", nil)
	if code != 0 {
		t.Fatalf("600 bytes must pass: %d %s", code, errs)
	}
	code, _, errs, _ = hdBuild(t, "FROM scratch\nCOPY <<A <<B /d/\n"+body+"A\n"+body+"B\n", nil)
	if code == 0 || !strings.Contains(errs, "limit") {
		t.Errorf("two bodies over the total limit: exit %d %s", code, errs)
	}
	maxHeredocBytes = old
	// a body well beyond the default limit is refused by size, not by running out of memory
	maxHeredocBytes = 64 << 10
	code, _, errs, _ = hdBuild(t, "FROM scratch\nCOPY <<EOF /big\n"+strings.Repeat(strings.Repeat("y", 1000)+"\n", 100)+"EOF\n", nil)
	if code == 0 || !strings.Contains(errs, "limit") {
		t.Errorf("large body: exit %d %.200s", code, errs)
	}
}

func TestHeredocLargeBodyAtDefaultLimit(t *testing.T) {
	// 1 MiB of text, 10000 lines: well inside the default limit
	body := strings.Repeat(strings.Repeat("z", 99)+"\n", 10000)
	code, _, errs, lay := hdBuild(t, "FROM scratch\nCOPY <<'EOF' /big.txt\n"+body+"EOF\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %.300s", code, errs)
	}
	if got := hdLayer(t, lay, -1)["big.txt"].body; got != body {
		t.Errorf("large body differs: %d vs %d bytes", len(got), len(body))
	}
}

func TestHeredocDeterministicAndTempFree(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	df := "FROM scratch\nARG V=1\nCOPY --chmod=0755 <<A <<'B' /d/\nv=$V\nA\nv=$V\nB\n"
	c1, d1, e1, _ := hdBuild(t, df, nil)
	c2, d2, _, _ := hdBuild(t, df, nil)
	if c1 != 0 || c2 != 0 || d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("not reproducible: %d %q %d %q %s", c1, d1, c2, d2, e1)
	}
	// failed builds leave nothing either
	hdBuild(t, "FROM scratch\nCOPY <<A <<B /not-a-dir\na\nA\nb\nB\n", nil)
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		var n []string
		for _, e := range left {
			n = append(n, e.Name())
		}
		t.Errorf("temp files left behind: %v", n)
	}
}

func TestHeredocSameRulesAsCopyOfAFile(t *testing.T) {
	// A heredoc file and a context file with the same bytes give the same layer (same code path, same dirs and modes).
	h := "FROM scratch\nCOPY --chown=5:6 --chmod=0750 <<'EOF' /a/b/c.txt\nsame\nEOF\n"
	f := "FROM scratch\nCOPY --chown=5:6 --chmod=0750 c.txt /a/b/c.txt\n"
	_, _, e1, lh := hdBuild(t, h, nil)
	_, _, e2, lf := hdBuild(t, f, map[string]string{"c.txt": "same\n"})
	a, b := hdLayer(t, lh, -1), hdLayer(t, lf, -1)
	if len(a) != len(b) {
		t.Fatalf("layers differ: %v vs %v\n%s%s", hdNames(a), hdNames(b), e1, e2)
	}
	for n, x := range a {
		y := b[n]
		if x.body != y.body || x.hdr.Mode != y.hdr.Mode || x.hdr.Uid != y.hdr.Uid || x.hdr.Gid != y.hdr.Gid || x.hdr.Typeflag != y.hdr.Typeflag {
			t.Errorf("%s differs: %+v vs %+v", n, x.hdr, y.hdr)
		}
	}
}
