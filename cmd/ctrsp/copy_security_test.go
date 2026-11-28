//go:build unix

package main

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"containersplice.org/containersplice/internal/image"
)

// Adversarial build contexts (docs/SECURITY-HARDENING.md). Every test
// runs the real CLI path (run -> parser -> copySpecs -> AppendFiles) and checks
// (a) a loud, specific error, and (b) that nothing outside the context was read:
//   - secret.txt, outside the context, holds a marker that must never appear in a layer;
//   - secret.fifo, outside the context, is a FIFO: opening it for reading would
//     BLOCK forever, so a build that opens it hangs and the test fails by timeout.

const secMarker = "OUTSIDE-THE-CONTEXT-SECRET-7c1d"

type secEnv struct {
	t       *testing.T
	root    string // parent of the context
	ctx     string
	secret  string // regular file outside the context
	fifo    string // FIFO outside the context
	outside string // directory outside the context, holding both
}

func newSec(t *testing.T) *secEnv {
	t.Helper()
	root := t.TempDir()
	e := &secEnv{t: t, root: root, ctx: filepath.Join(root, "ctx"), outside: filepath.Join(root, "outside")}
	for _, d := range []string{e.ctx, e.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.secret = filepath.Join(e.outside, "secret.txt")
	e.fifo = filepath.Join(e.outside, "secret.fifo")
	os.WriteFile(e.secret, []byte(secMarker), 0o644)
	os.WriteFile(filepath.Join(root, "top-secret.txt"), []byte(secMarker), 0o644) // also reachable as ../top-secret.txt
	if err := syscall.Mkfifo(e.fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	os.WriteFile(filepath.Join(e.ctx, "ok.txt"), []byte("fine"), 0o644)
	return e
}

func (e *secEnv) file(rel, content string) {
	p := filepath.Join(e.ctx, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *secEnv) link(rel, target string) {
	p := filepath.Join(e.ctx, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.Symlink(target, p); err != nil {
		e.t.Fatal(err)
	}
}

// build runs one Dockerfile; it fails the test if the build blocks (FIFO opened).
// It returns exit code, stderr, and every layer entry (name -> header+body) of the output.
func (e *secEnv) build(df string, extra ...string) (int, string, []secEnt) {
	e.t.Helper()
	e.file("Dockerfile", df)
	lay := filepath.Join(e.t.TempDir(), "out")
	type res struct {
		code int
		err  string
	}
	ch := make(chan res, 1)
	go func() {
		var out, errb strings.Builder
		args := append([]string{"build", "-C", e.ctx, "-f", filepath.Join(e.ctx, "Dockerfile"), "--layout", lay, "--quiet"}, extra...)
		code := run(args, &out, &errb)
		ch <- res{code, errb.String()}
	}()
	select {
	case r := <-ch:
		var ents []secEnt
		if r.code == 0 {
			ents = readAllEntries(e.t, lay)
		}
		for _, en := range ents {
			if strings.Contains(en.body, secMarker) {
				e.t.Errorf("OUTSIDE SECRET COPIED into %q (Dockerfile %q)", en.hdr.Name, df)
			}
		}
		if strings.Contains(r.err, secMarker) {
			e.t.Errorf("secret content in error output: %s", r.err)
		}
		return r.code, r.err, ents
	case <-time.After(20 * time.Second):
		e.t.Fatalf("build did not finish within 20s: it probably opened the outside FIFO (Dockerfile %q)", df)
		return 0, "", nil
	}
}

type secEnt struct {
	hdr  tar.Header
	body string
}

func readAllEntries(t *testing.T, lay string) []secEnt {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	var out []secEnt
	for _, l := range ls {
		rc, err := l.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(tr)
			out = append(out, secEnt{*h, string(b)})
		}
		rc.Close()
	}
	return out
}

func (e *secEnv) mustFail(df, wantInErr string) {
	e.t.Helper()
	code, errs, ents := e.build(df)
	if code == 0 {
		e.t.Errorf("Dockerfile %q must fail, built %d entries", df, len(ents))
		return
	}
	if code != 1 && code != 2 {
		e.t.Errorf("exit %d for %q", code, df)
	}
	if !strings.Contains(errs, wantInErr) {
		e.t.Errorf("Dockerfile %q: error %q does not contain %q", df, errs, wantInErr)
	}
}

func TestSecuritySymlinkFarmCannotEscapeContext(t *testing.T) {
	e := newSec(t)
	e.link("rel", "../outside/secret.txt")
	e.link("abs", e.secret)
	e.link("fifo-rel", "../outside/secret.fifo")
	e.link("fifo-abs", e.fifo)
	e.link("chain1", "chain2")
	e.link("chain2", "chain3")
	e.link("chain3", "../outside/secret.txt")
	e.link("loopA", "loopB")
	e.link("loopB", "loopA")
	e.link("self", "self")
	e.link("dirlink", "../outside") // directory outside
	e.link("dl1", "dl2")            // link to a link to a directory outside
	e.link("dl2", e.outside)
	e.link("up", "..")  // the parent of the context
	e.link("root", "/") // the host root
	e.link("dots", "a/../../outside/secret.txt")
	e.link("deep/deeper/ex", "../../../outside/secret.txt") // escapes only via the real parent path
	e.link("inctx", "ok.txt")                               // a harmless in-context link, for the positive control

	for _, c := range []struct{ src, want string }{
		{"rel", "outside the build context"},
		{"abs", "outside the build context"},
		{"fifo-rel", "outside the build context"},
		{"fifo-abs", "outside the build context"},
		{"chain1", "outside the build context"},
		{"dirlink", "outside the build context"},
		{"dl1", "outside the build context"},
		{"up", "outside the build context"},
		{"root", "outside the build context"},
		{"dots", ""},
		{"deep/deeper/ex", "outside the build context"},
		{"dirlink/secret.txt", "outside the build context"}, // through an intermediate component
		{"dl1/secret.txt", "outside the build context"},
		{"dirlink/secret.fifo", "outside the build context"},
		{"up/top-secret.txt", "outside the build context"},
		{"root/etc/passwd", "outside the build context"},
		{"loopA", ""},
		{"self", ""},
	} {
		e.mustFail("FROM scratch\nCOPY "+c.src+" /x\n", c.want)
		e.mustFail("FROM scratch\nCOPY "+c.src+" /x/\n", c.want)
	}
	// positive control: a link INSIDE the context is followed and copied under its own name
	code, errs, ents := e.build("FROM scratch\nCOPY inctx /x/\n")
	if code != 0 {
		t.Fatalf("in-context link: %d %s", code, errs)
	}
	found := false
	for _, en := range ents {
		if en.hdr.Name == "x/inctx" && en.body == "fine" {
			found = true
		}
	}
	if !found {
		t.Errorf("in-context link not copied as file: %+v", ents)
	}
}

// Symlinks INSIDE a copied directory are stored as symlinks and never followed,
// so a directory full of links to outside files copies no outside bytes.
func TestSecurityDirectoryWithEscapingSymlinksIsCopiedVerbatim(t *testing.T) {
	e := newSec(t)
	e.file("tree/real.txt", "real")
	e.link("tree/rel", "../../outside/secret.txt")
	e.link("tree/abs", e.secret)
	e.link("tree/fifo", e.fifo)
	e.link("tree/dir", e.outside)
	e.link("tree/sub/up", "../..")
	e.link("tree/loop", "loop")
	code, errs, ents := e.build("FROM scratch\nCOPY tree /t\n")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	links := map[string]string{}
	for _, en := range ents {
		if en.hdr.Typeflag == tar.TypeSymlink {
			links[en.hdr.Name] = en.hdr.Linkname
		}
	}
	if links["t/abs"] != e.secret || links["t/rel"] != "../../outside/secret.txt" || links["t/loop"] != "loop" || len(links) != 6 {
		t.Errorf("links not stored verbatim: %v", links)
	}
	// --normalize-modes and an explicit --chmod/--chown must not change that
	code, errs, _ = e.build("FROM scratch\nCOPY --chmod=0777 --chown=1:1 tree /t\n", "--normalize-modes")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
}

func TestSecurityWildcardsCannotEscape(t *testing.T) {
	e := newSec(t)
	e.link("up", "..")
	e.link("out", "../outside")
	e.link("leak", "../outside/secret.txt")
	e.file("sub/a.txt", "a")
	for _, c := range []struct{ src, want string }{
		{"../*", "outside the build context"},
		{"../outside/*", "outside the build context"},
		{"/*", "outside the build context"},
		{"/etc/*", "outside the build context"},
		{"[.][.]/*", "no files"},
		{".[.]/outside/secret.txt", ""},
		{"?./outside/secret.txt", ""},
		{"*/../../outside/secret.txt", ""},
		{"up/*", "outside the build context"}, // lists the PARENT via a symlink, then refuses every match
		{"up/o*/secret.*", "outside the build context"},
		{"out/*", "outside the build context"},
		{"out/secret.*", "outside the build context"},
		{"le*", "outside the build context"},
		{"*", ""}, // matches several things incl. links: needs dest dir; see below
		{"sub/../../*", "outside the build context"},
		{"**/secret.txt", "'**'"},
		{"[", ""},
	} {
		code, errs, ents := e.build("FROM scratch\nCOPY " + c.src + " /x/\n")
		if code == 0 {
			// "*" legitimately builds only if every match is inside the context; the escaping links make it fail
			t.Errorf("COPY %s must fail, built %d entries", c.src, len(ents))
			continue
		}
		if c.want != "" && !strings.Contains(errs, c.want) {
			t.Errorf("COPY %s: %q does not contain %q", c.src, errs, c.want)
		}
	}
}

// Names a hostile repository can contain. Nothing here may crash, and the
// layer must carry the bytes of the name exactly (no normalisation, no folding).
func TestSecurityHostileFileNames(t *testing.T) {
	e := newSec(t)
	names := []string{
		"new\nline", "tab\there", "sp ace", "-rf", "--chown=0:0", "é", "é", // NFC and NFD of the same text: two files
		"\u202etxt.exe", "Readme", "readme", "README", "a:b", "*star", "[br", "q?", "$VAR", "`bt`", "'q'", "\"dq\"", "back\\slash",
		strings.Repeat("n", 255),
	}
	for _, n := range names {
		e.file("hostile/"+n, "content-"+n)
	}
	code, errs, ents := e.build("FROM scratch\nCOPY hostile /h\n")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	got := map[string]string{}
	for _, en := range ents {
		got[en.hdr.Name] = en.body
		if err := checkSecName(en.hdr.Name); err != nil {
			t.Errorf("%v", err)
		}
	}
	for _, n := range names {
		if got["h/"+n] != "content-"+n {
			t.Errorf("name %q lost or altered in the layer", n)
		}
	}
	// the NFC and NFD spellings and the three case variants are distinct entries: ctrsp does
	// not detect names that COLLIDE on a case- or normalisation-folding file system (residual R-4).
	if len(got) < len(names) {
		t.Errorf("entries collapsed: %d < %d", len(got), len(names))
	}
	// a source whose text is a different Unicode spelling of an existing file does NOT match it
	e.mustFail("FROM scratch\nCOPY é.nope /x\n", "")
}

func checkSecName(n string) error {
	if strings.ContainsRune(n, 0) || strings.HasPrefix(n, "/") {
		return os.ErrInvalid
	}
	for _, s := range strings.Split(strings.TrimSuffix(n, "/"), "/") {
		if s == ".." || s == "." || s == "" {
			return os.ErrInvalid
		}
	}
	return nil
}

func TestSecurityOverlongAndNULNamesFailLoudly(t *testing.T) {
	e := newSec(t)
	e.mustFail("FROM scratch\nCOPY "+strings.Repeat("n", 300)+" /x\n", "")    // ENAMETOOLONG
	e.mustFail("FROM scratch\nCOPY "+strings.Repeat("d/", 3000)+"f /x\n", "") // > PATH_MAX
	e.mustFail("FROM scratch\nCOPY ok\x00.txt /x\n", "")                      // NUL in a source
	e.mustFail("FROM scratch\nCOPY ok.txt /x\x00y\n", "")                     // NUL in a destination
	e.mustFail("FROM scratch\nWORKDIR /w\x00x\nCOPY ok.txt .\n", "")          // NUL via WORKDIR
}

// Destinations that try to climb out of the image root are normalised like Docker
// does (".." at the root stays at the root) and only ever produce clean names.
func TestSecurityDestinationsStayInsideImageRoot(t *testing.T) {
	e := newSec(t)
	for _, dst := range []string{"/../../etc/x", "/a/../../../etc/x", "../../etc/x", "/etc/cron.d/../../../root/x", `..\..\etc\x`, "//etc//x", "/./etc/./x"} {
		code, errs, ents := e.build("FROM scratch\nWORKDIR /w/d\nCOPY ok.txt " + dst + "\n")
		if code != 0 {
			continue // refusing is fine too
		}
		for _, en := range ents {
			if err := checkSecName(en.hdr.Name); err != nil {
				t.Errorf("dest %q: unclean entry name %q", dst, en.hdr.Name)
			}
		}
		_ = errs
	}
}

// Finding S-1 (FIXED in this PR): a context file or DIRECTORY whose name starts with ".wh." was copied
// verbatim and every OCI layer applier reads such a name as a whiteout: it deletes a lower-layer path (or,
// as ".wh..wh..opq", hides the whole lower directory), so a repository the author does not control could
// remove base-image files with a plain COPY. The build now fails loudly for any path component with that prefix.
func TestContextWhiteoutNamesAreRefused(t *testing.T) {
	for name, files := range map[string][]string{
		"file":      {"evil/.wh.passwd"},
		"opaque":    {"evil/.wh..wh..opq"},
		"directory": {"evil/.wh.passwd/child"},
		"deep":      {"evil/a/b/.wh.x"},
	} {
		e := newSec(t)
		for _, f := range files {
			e.file(f, "x")
		}
		e.file("evil/harmless", "h")
		code, errs, ents := e.build("FROM scratch\nCOPY evil /etc/\n")
		if code == 0 {
			t.Errorf("%s: built %d entries, a whiteout-named path got into a layer", name, len(ents))
			continue
		}
		if !strings.Contains(errs, "whiteout") {
			t.Errorf("%s: unspecific error %q", name, errs)
		}
	}
	// a single file source is checked too, and ordinary names that merely contain ".wh." are fine
	e := newSec(t)
	e.file("x.wh.y", "ok")
	e.file(".wh.single", "x")
	if code, _, _ := e.build("FROM scratch\nCOPY .wh.single /etc/\n"); code == 0 {
		t.Error("single whiteout-named source accepted")
	}
	if code, errs, _ := e.build("FROM scratch\nCOPY x.wh.y /etc/\n"); code != 0 {
		t.Errorf("x.wh.y refused: %s", errs)
	}
}

// Finding R-1 (residual, low): globContext lists a directory BEFORE the
// containment check, and it follows a symlinked directory to do so. A symlink
// "up -> .." plus `COPY up/* /x/` therefore reads the directory OUTSIDE the
// context (names only, never file content) and the error message names one of
// the outside entries and its real path. Nothing is copied. Pinned so a fix
// (check the directory before ReadDir) is noticed.
func TestKnownFindingGlobListsDirectoryOutsideContext(t *testing.T) {
	e := newSec(t)
	e.link("up", "..")
	code, errs, _ := e.build("FROM scratch\nCOPY up/* /x/\n")
	if code == 0 {
		t.Fatal("must fail")
	}
	if !strings.Contains(errs, "up/outside") {
		t.Fatalf("finding R-1 appears FIXED (error no longer names outside entries): %q; invert this test and update docs/SECURITY-HARDENING.md", errs)
	}
}
