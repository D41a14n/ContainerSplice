package main

import (
	"archive/tar"
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
)

// COPY --parents (and MAINTAINER) against results measured with docker buildx
// 0.30.1 over alpine:3.20 (probes q1..q9, 2026-12-07). Context modes: a 0750,
// a/b 0700, a/b/c 0755, etc 0700, etc/app 0755; files 0644.
func TestCopyParentsMatchesDocker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("context directory modes are POSIX")
	}
	c := &fullLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	b := strings.TrimPrefix(srv.URL, "http://") + "/base:v1"
	alpineLike(t, b) // etc/, usr/, usr/bin/ exist

	ctx := t.TempDir()
	for _, f := range []string{"a/b/c/f1.txt", "a/b/g.txt", "etc/app/conf", "x/y/h.txt", "p/s/f", "q/s/g"} {
		if err := os.MkdirAll(filepath.Join(ctx, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ctx, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []struct {
		p string
		m os.FileMode
	}{{"a", 0o750}, {"a/b", 0o700}, {"a/b/c", 0o755}, {"etc", 0o700}, {"etc/app", 0o755}, {"p/s", 0o700}, {"q/s", 0o750}} {
		if err := os.Chmod(filepath.Join(ctx, d.p), d.m); err != nil {
			t.Fatal(err)
		}
	}
	build := func(t *testing.T, copy, ignore string) []string {
		t.Helper()
		if ignore != "" {
			if err := os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte(ignore+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(filepath.Join(ctx, ".dockerignore"))
		}
		dfp := filepath.Join(t.TempDir(), "Dockerfile")
		if err := os.WriteFile(dfp, []byte("FROM "+b+"\nCOPY "+copy+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		lay := filepath.Join(t.TempDir(), "out")
		var out, errb strings.Builder
		if code := run([]string{"build", "-q", "-C", ctx, "-f", dfp, "--layout", lay, "--insecure"}, &out, &errb); code != 0 {
			t.Fatalf("COPY %s: exit %d: %s", copy, code, errb.String())
		}
		img := msImage(t, lay)
		var got []string
		for _, e := range msLayer(t, img, nLayers(t, img)-1) {
			got = append(got, fmt.Sprintf("%04o %d:%d %s", e.hdr.Mode, e.hdr.Uid, e.hdr.Gid, e.hdr.Name))
		}
		sort.Strings(got)
		return got
	}
	tests := []struct{ name, copy, ignore, want string }{
		{"q1 file keeps its context path; parents take the context modes", "--parents a/b/c/f1.txt /out/", "",
			"0755 0:0 out/|0750 0:0 out/a/|0700 0:0 out/a/b/|0755 0:0 out/a/b/c/|0644 0:0 out/a/b/c/f1.txt"},
		{"q2 --chown and --chmod apply to every parent exactly", "--parents --chown=1000:1000 --chmod=0640 a/b/c/f1.txt /out/", "",
			"0640 1000:1000 out/|0640 1000:1000 out/a/|0640 1000:1000 out/a/b/|0640 1000:1000 out/a/b/c/|0640 1000:1000 out/a/b/c/f1.txt"},
		{"q3 a /./ pivot keeps only the part after it", "--parents ./a/./b/c/f1.txt /existing/", "",
			"0700 0:0 existing/b/|0755 0:0 existing/b/c/|0644 0:0 existing/b/c/f1.txt|0755 0:0 existing/"},
		{"q4 directory source keeps its own mode; .dockerignore applies", "--parents a/b /out/", "a/b/c",
			"0755 0:0 out/|0750 0:0 out/a/|0700 0:0 out/a/b/|0644 0:0 out/a/b/g.txt"},
		{"q5 --chmod 0777", "--parents --chmod=0777 a/b/c/f1.txt /out/", "",
			"0755 0:0 out/|0777 0:0 out/a/|0777 0:0 out/a/b/|0777 0:0 out/a/b/c/|0777 0:0 out/a/b/c/f1.txt"},
		{"q6 KD-011: --chmod=000 leaves the created destination 0755 (Docker: 0000)", "--parents --chmod=000 a/b/c/f1.txt /out/", "",
			"0755 0:0 out/|0000 0:0 out/a/|0000 0:0 out/a/b/|0000 0:0 out/a/b/c/|0000 0:0 out/a/b/c/f1.txt"},
		{"q7 an existing base directory is replaced by the context one, like Docker", "--parents etc/app/conf /", "",
			"0700 0:0 etc/|0755 0:0 etc/app/|0644 0:0 etc/app/conf"},
		{"q8 --chown alone keeps the context modes", "--parents --chown=1000 a/b/c/f1.txt /out/", "",
			"0755 1000:1000 out/|0750 1000:1000 out/a/|0700 1000:1000 out/a/b/|0755 1000:1000 out/a/b/c/|0644 1000:1000 out/a/b/c/f1.txt"},
		{"q9 the destination is a directory even without a trailing slash", "--parents a/b/c/f1.txt /out/f1.txt", "",
			"0755 0:0 out/|0755 0:0 out/f1.txt/|0750 0:0 out/f1.txt/a/|0700 0:0 out/f1.txt/a/b/|0755 0:0 out/f1.txt/a/b/c/|0644 0:0 out/f1.txt/a/b/c/f1.txt"},
		{"review #249: one name from two sources with different pivots", "--parents a/./b/c/f1.txt a/b/c/f1.txt /out/", "",
			"0755 0:0 out/|0700 0:0 out/b/|0755 0:0 out/b/c/|0644 0:0 out/b/c/f1.txt|0750 0:0 out/a/|0700 0:0 out/a/b/|0755 0:0 out/a/b/c/|0644 0:0 out/a/b/c/f1.txt"},
		{"review #249: Docker pivots on the first /./", "--parents a/./b/./c/f1.txt /out/", "",
			"0755 0:0 out/|0700 0:0 out/b/|0755 0:0 out/b/c/|0644 0:0 out/b/c/f1.txt"},
		{"review #249: a shared parent takes the last source's mode", "--parents p/./s/f q/./s/g /out/", "",
			"0755 0:0 out/|0750 0:0 out/s/|0644 0:0 out/s/f|0644 0:0 out/s/g"},
		{"wildcard and several sources share parents", "--parents a/b/c/*.txt x/y/h.txt /out/", "",
			"0755 0:0 out/|0750 0:0 out/a/|0700 0:0 out/a/b/|0755 0:0 out/a/b/c/|0644 0:0 out/a/b/c/f1.txt|0755 0:0 out/x/|0755 0:0 out/x/y/|0644 0:0 out/x/y/h.txt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := strings.Split(tc.want, "|")
			sort.Strings(want)
			if got := build(t, tc.copy, tc.ignore); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("COPY %s\ngot  %s\nwant %s", tc.copy, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
			}
		})
	}
}

func TestCopyParentsRefusals(t *testing.T) {
	tests := map[string]string{
		"COPY --parents --exclude=*.log . /o/\n": "not wired",
		"COPY --parents */./x /o/\n":             "wildcards before the /./ pivot",
		"COPY --parents <<EOF /o/f\nx\nEOF\n":    "--parents",
		"COPY --parents . /o/\n":                 "keeps no path",
		"COPY --parents sub/./ /o/\n":            "keeps no path",
	}
	for cp, want := range tests {
		code, errs, _ := exBuild(t, "FROM scratch\n"+cp, exTree)
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %q (want %q)", cp, code, errs, want)
		}
	}
}

func TestMaintainerSetsAuthor(t *testing.T) {
	code, errs, lay := exBuild(t, "FROM scratch\nMAINTAINER Jane Doe <jane@example.org>\nCOPY a.txt /a\n", exTree)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := msImage(t, lay)
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if cf.Author != "Jane Doe <jane@example.org>" || len(cf.Config.Labels) != 0 {
		t.Errorf("author %q labels %v; Docker sets only the author", cf.Author, cf.Config.Labels)
	}
	if !strings.Contains(errs, "MAINTAINER is deprecated") {
		t.Errorf("the deprecation warning is missing: %q", errs)
	}
}

// COPY --link: BuildKit builds the layer on an empty base, so every created
// directory is in the layer with the --chown owner, replacing a base directory;
// with --chmod the result is that of a plain COPY (measured: probes r1-r4, m5).
func TestCopyLinkMatchesDocker(t *testing.T) {
	c := &fullLog{h: registry.New()}
	srv := httptest.NewServer(c)
	defer srv.Close()
	b := strings.TrimPrefix(srv.URL, "http://") + "/base:v1"
	alpineLike(t, b) // etc/, usr/, usr/bin/ exist
	ctx := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	var tb bytes.Buffer // archive u/n.txt without an entry for u/
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: "u/n.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("n"))
	tw.Close()
	if err := os.WriteFile(filepath.Join(ctx, "n.tar"), tb.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func(steps string) string {
		t.Helper()
		dfp := filepath.Join(t.TempDir(), "Dockerfile")
		df := "FROM " + b + " AS s\nFROM " + b + "\n" + steps + "\n"
		if err := os.WriteFile(dfp, []byte(df), 0o644); err != nil {
			t.Fatal(err)
		}
		lay := filepath.Join(t.TempDir(), "out")
		var out, errb strings.Builder
		if code := run([]string{"build", "-q", "-C", ctx, "-f", dfp, "--layout", lay, "--insecure"}, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", steps, code, errb.String())
		}
		img := msImage(t, lay)
		var got []string
		for _, e := range msLayer(t, img, nLayers(t, img)-1) {
			got = append(got, fmt.Sprintf("%04o %d:%d %s", e.hdr.Mode, e.hdr.Uid, e.hdr.Gid, e.hdr.Name))
		}
		sort.Strings(got)
		return strings.Join(got, "|")
	}
	// Each case is the last layer of a docker buildx 0.30.1 build on alpine:3.20 (probes l1-l11, m1-m5, r1-r4, h1, s1, a1-a5).
	for _, tc := range []struct{ step, want string }{
		{"COPY --link --chown=1000 a.txt /etc/x/a.txt", "0644 1000:1000 etc/x/a.txt|0755 1000:1000 etc/|0755 1000:1000 etc/x/"},
		{"COPY --chown=1000 a.txt /etc/x/a.txt", "0644 1000:1000 etc/x/a.txt|0755 1000:1000 etc/x/"},
		{"COPY --link --chown=1000 --chmod=0700 a.txt /etc/x/a.txt", "0700 1000:1000 etc/x/|0700 1000:1000 etc/x/a.txt"},
		{"COPY --link a.txt /etc/", "0644 0:0 etc/a.txt|0755 0:0 etc/"},
		{"COPY --link --chown=1000 <<EOF /etc/x/f\nhi\nEOF", "0644 1000:1000 etc/x/f|0755 1000:1000 etc/|0755 1000:1000 etc/x/"},
		{"COPY --link --from=s --chown=1000 /etc/os-release /etc/x/h", "0644 1000:1000 etc/x/h|0755 1000:1000 etc/|0755 1000:1000 etc/x/"},
		{"ADD --link --chown=1000 a.txt /etc/x/a.txt", "0644 1000:1000 etc/x/a.txt|0755 1000:1000 etc/|0755 1000:1000 etc/x/"},
		{"ADD --link --chown=1000 n.tar /etc/z/", "0644 1000:1000 etc/z/u/n.txt|0755 0:0 etc/z/u/|0755 1000:1000 etc/|0755 1000:1000 etc/z/"},
	} {
		want := strings.Split(tc.want, "|")
		sort.Strings(want)
		if got := build(tc.step); got != strings.Join(want, "|") {
			t.Errorf("%s\ngot  %s\nwant %s", tc.step, got, strings.Join(want, "|"))
		}
	}
}
