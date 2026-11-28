package main

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"containersplice.org/containersplice/internal/image"
)

// buildCtx builds a Dockerfile in a context prepared by setup and returns exit code, stderr and layout dir.
func buildCtx(t *testing.T, df string, setup func(ctx string)) (int, string, string) {
	t.Helper()
	ctx := t.TempDir()
	os.WriteFile(filepath.Join(ctx, "a.txt"), []byte("hello\n"), 0o644)
	os.MkdirAll(filepath.Join(ctx, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(ctx, "sub", "x.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(ctx, "sub", "deep", "y.txt"), []byte("y"), 0o644)
	if setup != nil {
		setup(ctx)
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	var out, errb strings.Builder
	code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, &out, &errb)
	return code, errb.String(), lay
}

// lastLayer lists name -> mode of the last layer of the layout image.
func lastLayer(t *testing.T, lay string) map[string]int64 {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, err := img.Layers()
	if err != nil || len(ls) == 0 {
		t.Fatalf("layers: %v %d", err, len(ls))
	}
	rc, err := ls[len(ls)-1].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got := map[string]int64{}
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		got[strings.TrimSuffix(h.Name, "/")] = h.Mode & 0o7777
	}
}

func TestCopyDestinationSemantics(t *testing.T) {
	tests := []struct {
		name string
		df   string
		want []string
	}{
		{"dot under workdir", "FROM scratch\nWORKDIR /app\nCOPY a.txt .\n", []string{"app/a.txt"}},
		{"dot-slash under workdir", "FROM scratch\nWORKDIR /app\nCOPY a.txt ./\n", []string{"app/a.txt"}},
		{"relative file path", "FROM scratch\nWORKDIR /app\nCOPY a.txt b.txt\n", []string{"app/b.txt"}},
		{"trailing slash is dir", "FROM scratch\nCOPY a.txt /dir/\n", []string{"dir/a.txt"}},
		{"no slash is file path", "FROM scratch\nCOPY a.txt /dir\n", []string{"dir"}},
		{"dir source copies contents", "FROM scratch\nCOPY sub /d\n", []string{"d/x.txt", "d/deep/y.txt"}},
		{"dir source to workdir", "FROM scratch\nWORKDIR /w\nCOPY sub .\n", []string{"w/x.txt", "w/deep/y.txt"}},
		{"several sources", "FROM scratch\nCOPY a.txt sub/x.txt /m/\n", nil}, // two layers; last holds x.txt
		{"link accepted", "FROM scratch\nCOPY --link a.txt /a\n", []string{"a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, errs, lay := buildCtx(t, tc.df, nil)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			got := lastLayer(t, lay)
			if tc.want == nil {
				if _, ok := got["m/x.txt"]; !ok {
					t.Errorf("got %v", got)
				}
				return
			}
			for _, w := range tc.want {
				if _, ok := got[w]; !ok {
					t.Errorf("missing %q in %v", w, got)
				}
			}
			if _, bad := got["app"]; bad && strings.Contains(tc.name, "dot") {
				if len(got) == 1 {
					t.Errorf("COPY into dir produced a file named app: %v", got)
				}
			}
		})
	}
}

func TestCopyChmod(t *testing.T) {
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY --chmod=0600 a.txt /a\n", nil)
	if code != 0 || lastLayer(t, lay)["a"] != 0o600 {
		t.Fatalf("exit %d %s %v", code, errs, lastLayer(t, lay))
	}
	for chmod, want := range map[string]int64{"4755": 0o4755, "2755": 0o2755, "1777": 0o1777, "000": 0, "0640": 0o640} {
		code, errs, lay := buildCtx(t, "FROM scratch\nCOPY --chmod="+chmod+" a.txt /a\n", nil)
		if code != 0 {
			t.Fatalf("--chmod=%s: build failed: exit %d %s", chmod, code, errs)
		}
		if got := lastLayer(t, lay)["a"]; got != want {
			t.Errorf("--chmod=%s: mode %o, want %o", chmod, got, want)
		}
	}
	for _, bad := range []string{"u+x", "a=rx", "8", "17777", "0o755", "-1"} {
		code, errs, _ := buildCtx(t, "FROM scratch\nCOPY --chmod="+bad+" a.txt /a\n", nil)
		if code != 1 || !strings.Contains(errs, "octal") && !strings.Contains(errs, "range") {
			t.Errorf("--chmod=%s must fail loudly: exit %d %s", bad, code, errs)
		}
	}
	// --chmod: exactly M inside the copied tree; the created destination directory gets M&0777&^022 (D-027)
	code, errs, lay = buildCtx(t, "FROM scratch\nCOPY --chmod=0700 sub /d\n", nil)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	got := lastLayer(t, lay)
	if got["d/x.txt"] != 0o700 || got["d/deep"] != 0o700 || got["d"] != 0o700 {
		t.Errorf("chmod on dir source: %o %o %o (inside: exactly M; created destination dir: M&0777&^022)", got["d/x.txt"], got["d/deep"], got["d"])
	}
}

func TestCopyAmbiguousDest(t *testing.T) {
	code, errs, _ := buildCtx(t, "FROM scratch\nCOPY a.txt sub/x.txt /m\n", nil)
	if code != 1 || !strings.Contains(errs, "ending in /") {
		t.Errorf("%d %s", code, errs)
	}
}

func TestCopySymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "s.txt"), []byte("secret"), 0o644)
	setup := func(ctx string) {
		if err := os.Symlink(outside, filepath.Join(ctx, "sec")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		os.Symlink(filepath.Join(outside, "s.txt"), filepath.Join(ctx, "file-link"))
		os.Symlink("a.txt", filepath.Join(ctx, "ok-link"))
	}
	for _, src := range []string{"sec/s.txt", "sec", "file-link"} {
		code, errs, _ := buildCtx(t, "FROM scratch\nCOPY "+src+" /x\n", setup)
		if code != 1 || !strings.Contains(errs, "outside the build context") {
			t.Errorf("COPY %s: exit %d %s", src, code, errs)
		}
	}
	// A symlink that stays inside the context is followed like Docker does and copied under the link's name.
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY ok-link /d/\n", setup)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if _, ok := lastLayer(t, lay)["d/ok-link"]; !ok {
		t.Errorf("got %v", lastLayer(t, lay))
	}
}

// layerHas checks presence (want) and absence (not) of names in the last layer.
func layerHas(t *testing.T, label string, got map[string]int64, want, not []string) {
	t.Helper()
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Errorf("%s: %q missing from %v", label, w, got)
		}
	}
	for _, n := range not {
		if _, ok := got[n]; ok {
			t.Errorf("%s: %q must not be present, got %v", label, n, got)
		}
	}
}

func extraFiles(ctx string) {
	os.WriteFile(filepath.Join(ctx, "b.txt"), []byte("b"), 0o644)
	os.WriteFile(filepath.Join(ctx, "c.log"), []byte("c"), 0o644)
}

func TestCopyWildcard(t *testing.T) {
	ok := []struct {
		name, df  string
		want, not []string
	}{
		{"star", "COPY *.txt /d/", []string{"d/a.txt", "d/b.txt"}, []string{"d/c.log", "d/sub", "d/x.txt"}},
		{"question", "COPY ?.txt /d/", []string{"d/a.txt", "d/b.txt"}, []string{"d/c.log"}},
		{"class", "COPY [ab].txt /d/", []string{"d/a.txt", "d/b.txt"}, []string{"d/c.log"}},
		{"negated class", "COPY [^a].txt /d/", []string{"d/b.txt"}, []string{"d/a.txt"}},
		{"in subdir", "COPY sub/*.txt /d/", []string{"d/x.txt"}, []string{"d/deep", "d/a.txt"}},
		{"star never crosses slash", "COPY sub/*.txt /d/", []string{"d/x.txt"}, []string{"d/y.txt"}},
		{"wildcard dir element", "COPY */x.txt /d/", []string{"d/x.txt"}, []string{"d/a.txt"}},
		{"matches a directory", "COPY su* /d/", []string{"d/x.txt", "d/deep", "d/deep/y.txt"}, []string{"d/sub"}},
		{"single match to a file path", "COPY a.t?t /d/new.txt", []string{"d/new.txt"}, []string{"d/a.txt"}},
		{"relative to workdir", "WORKDIR /w\nCOPY *.log ./", []string{"w/c.log"}, []string{"w/a.txt"}},
	}
	for _, c := range ok {
		code, errs, lay := buildCtx(t, "FROM scratch\n"+c.df+"\n", extraFiles)
		if code != 0 {
			t.Errorf("%s: exit %d %s", c.name, code, errs)
			continue
		}
		layerHas(t, c.name, lastLayer(t, lay), c.want, c.not)
	}
	bad := []struct{ name, df, msg string }{
		{"no match", "COPY *.zip /d/", "matches no files"},
		{"no match in subdir", "COPY nodir/*.txt /d/", "matches no files"},
		{"several matches need dir dest", "COPY *.txt /d", "ending in /"},
		{"double star", "COPY **/x.txt /d/", "'**'"},
		{"bad pattern", "COPY a[ /d/", "syntax error"},
		{"escapes via dotdot", "COPY ../* /d/", "outside the build context"},
	}
	for _, c := range bad {
		code, errs, _ := buildCtx(t, "FROM scratch\n"+c.df+"\n", extraFiles)
		if code != 1 || !strings.Contains(errs, c.msg) {
			t.Errorf("%s: exit %d, stderr %q (want %q)", c.name, code, errs, c.msg)
		}
	}
}

func TestCopyWildcardSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "s.txt"), []byte("secret"), 0o644)
	setup := func(ctx string) {
		extraFiles(ctx)
		if err := os.Symlink(filepath.Join(outside, "s.txt"), filepath.Join(ctx, "evil.txt")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		os.Symlink(outside, filepath.Join(ctx, "evildir"))
	}
	for _, src := range []string{"*.txt", "evil*", "ev?l.txt", "evildir/*"} {
		code, errs, _ := buildCtx(t, "FROM scratch\nCOPY "+src+" /d/\n", setup)
		if code != 1 || !strings.Contains(errs, "outside the build context") {
			t.Errorf("COPY %s: exit %d %s", src, code, errs)
		}
	}
	// a wildcard that cannot reach the escaping link is fine
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY [ab].txt /d/\n", setup)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "safe wildcard", lastLayer(t, lay), []string{"d/a.txt", "d/b.txt"}, []string{"d/evil.txt"})
}

func withIgnore(content string) func(string) {
	return func(ctx string) {
		extraFiles(ctx)
		os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte(content), 0o644)
	}
}

func TestCopyDockerignore(t *testing.T) {
	ok := []struct {
		name, ignore string
		want, not    []string
	}{
		{"plain file", "c.log\n", []string{"d/a.txt", "d/b.txt"}, []string{"d/c.log"}},
		{"glob matches root only", "*.txt\n", []string{"d/sub/x.txt", "d/c.log"}, []string{"d/a.txt", "d/b.txt"}},
		{"double star matches everywhere", "**/*.txt\n", []string{"d/c.log", "d/sub/deep"}, []string{"d/a.txt", "d/sub/x.txt", "d/sub/deep/y.txt"}},
		{"negation re-includes", "*.txt\n!a.txt\n", []string{"d/a.txt"}, []string{"d/b.txt"}},
		{"negation order matters", "!a.txt\n*.txt\n", nil, []string{"d/a.txt", "d/b.txt"}},
		{"directory pattern", "sub\n", []string{"d/a.txt"}, []string{"d/sub", "d/sub/x.txt", "d/sub/deep/y.txt"}},
		{"nested directory pattern", "sub/deep\n", []string{"d/sub/x.txt"}, []string{"d/sub/deep", "d/sub/deep/y.txt"}},
		{"trailing slash, comments, blank lines", "# note\n\nsub/deep/\n", []string{"d/sub/x.txt"}, []string{"d/sub/deep/y.txt"}},
		{"rooted pattern", "/sub\n", []string{"d/a.txt"}, []string{"d/sub/x.txt"}},
		{"negation inside excluded dir", "sub\n!sub/x.txt\n", []string{"d/sub/x.txt", "d/a.txt"}, []string{"d/sub/deep", "d/sub/deep/y.txt"}},
		{"Dockerfile and .dockerignore excluded", "Dockerfile\n.dockerignore\n", []string{"d/a.txt"}, []string{"d/Dockerfile", "d/.dockerignore"}},
		{"Dockerfile and .dockerignore not excluded", "c.log\n", []string{"d/Dockerfile", "d/.dockerignore", "d/a.txt"}, []string{"d/c.log"}},
		{"blank file is a no-op", "\n", []string{"d/Dockerfile", "d/c.log", "d/sub/deep/y.txt"}, nil},
	}
	for _, c := range ok {
		code, errs, lay := buildCtx(t, "FROM scratch\nCOPY . /d/\n", withIgnore(c.ignore))
		if code != 0 {
			t.Errorf("%s: exit %d %s", c.name, code, errs)
			continue
		}
		layerHas(t, c.name, lastLayer(t, lay), c.want, c.not)
	}
	// directory source: patterns apply to the context path (sub/...), not to the path inside the source
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY sub /d/\n", withIgnore("sub/deep\n*.txt\n"))
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "dir source", lastLayer(t, lay), []string{"d/x.txt"}, []string{"d/deep", "d/deep/y.txt"})
	code, errs, lay = buildCtx(t, "FROM scratch\nCOPY sub /d/\n", withIgnore("x.txt\n"))
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "root-only pattern does not hit sub/x.txt", lastLayer(t, lay), []string{"d/x.txt"}, nil)
}

func TestCopyDockerignoreSourceExcluded(t *testing.T) {
	bad := []struct{ name, df, ignore string }{
		{"file", "COPY a.txt /d", "a.txt\n"},
		{"file by glob", "COPY a.txt /d", "*.txt\n"},
		{"directory", "COPY sub /d/", "sub\n"},
		{"directory inside", "COPY sub/deep /d/", "sub/deep\n"},
		{"all wildcard matches", "COPY *.txt /d/", "*.txt\n"},
		{"explicit file in excluded dir", "COPY sub/x.txt /d", "sub\n"},
	}
	for _, c := range bad {
		code, errs, _ := buildCtx(t, "FROM scratch\n"+c.df+"\n", withIgnore(c.ignore))
		if code != 1 || !strings.Contains(errs, "excluded by .dockerignore") {
			t.Errorf("%s: exit %d, stderr %q", c.name, code, errs)
		}
	}
	// a re-included child keeps an otherwise excluded directory source usable
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY sub /d/\n", withIgnore("sub\n!sub/x.txt\n"))
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "re-included", lastLayer(t, lay), []string{"d/x.txt"}, []string{"d/deep"})
}

func TestCopyDockerfileSpecificIgnoreWins(t *testing.T) {
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY . /d/\n", func(ctx string) {
		os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte("a.txt\n"), 0o644)
		os.WriteFile(filepath.Join(ctx, "Dockerfile.dockerignore"), []byte("sub\n"), 0o644)
	})
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "Dockerfile.dockerignore wins", lastLayer(t, lay), []string{"d/a.txt"}, []string{"d/sub", "d/sub/x.txt"})
}

func TestCopyDockerignoreSymlinkInsideNotFollowed(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "s.txt"), []byte("secret"), 0o644)
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY . /d/\n", func(ctx string) {
		if err := os.Symlink(outside, filepath.Join(ctx, "sub", "out")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte("sub/deep\n"), 0o644)
	})
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	layerHas(t, "symlink stored as link", lastLayer(t, lay), []string{"d/sub/out", "d/sub/x.txt"}, []string{"d/sub/deep", "d/sub/out/s.txt"})
}

func TestCopyWildcardAndIgnoreReproducible(t *testing.T) {
	ctx := t.TempDir()
	for _, f := range []string{"a.txt", "b.txt", "c.txt", "skip.txt"} {
		os.WriteFile(filepath.Join(ctx, f), []byte(f), 0o644)
	}
	os.MkdirAll(filepath.Join(ctx, "d", "e"), 0o755)
	os.WriteFile(filepath.Join(ctx, "d", "e", "f"), []byte("f"), 0o644)
	os.WriteFile(filepath.Join(ctx, ".dockerignore"), []byte("skip.txt\nd/e\n"), 0o644)
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte("FROM scratch\nCOPY *.txt /w/\nCOPY . /all/\n"), 0o644)
	var digests []string
	for i := 0; i < 2; i++ {
		var out, errb strings.Builder
		lay := filepath.Join(t.TempDir(), "out")
		if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, &out, &errb); code != 0 {
			t.Fatalf("%d %s", code, errb.String())
		}
		digests = append(digests, strings.TrimSpace(out.String()))
	}
	if digests[0] != digests[1] || !strings.HasPrefix(digests[0], "sha256:") {
		t.Errorf("not reproducible: %v", digests)
	}
}

// D-023 / KD-007: special bits on context files are cleared by default and an
// explicit --chmod still sets them.
func TestContextSpecialBitsClearedByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source mode bits are synthetic on Windows")
	}
	setup := func(ctx string) {
		os.WriteFile(filepath.Join(ctx, "g"), []byte("g"), 0o644)
		os.WriteFile(filepath.Join(ctx, "s"), []byte("s"), 0o644)
		os.Chmod(filepath.Join(ctx, "a.txt"), 0o755|os.ModeSetuid)
		os.Chmod(filepath.Join(ctx, "g"), 0o755|os.ModeSetgid)
		os.Chmod(filepath.Join(ctx, "s"), 0o777|os.ModeSticky)
	}
	code, errs, lay := buildCtx(t, "FROM scratch\nCOPY a.txt g s /d/\n", setup)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	got := lastLayer(t, lay)
	for n, want := range map[string]int64{"d/a.txt": 0o755, "d/g": 0o755, "d/s": 0o777} {
		if got[n] != want {
			t.Errorf("%s: mode %o, want %o (special bits must be cleared)", n, got[n], want)
		}
	}
	code, errs, lay = buildCtx(t, "FROM scratch\nCOPY --chmod=4755 a.txt /a\n", setup)
	if code != 0 || lastLayer(t, lay)["a"] != 0o4755 {
		t.Errorf("explicit --chmod=4755 must keep setuid: exit %d %s %v", code, errs, lastLayer(t, lay))
	}
}
