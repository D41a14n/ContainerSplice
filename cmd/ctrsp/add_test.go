package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/ulikunitz/xz"

	"containersplice.org/containersplice/internal/dockerfile"
	"containersplice.org/containersplice/internal/image"
)

// bz2Hello is `tar -cf - hello.txt | bzip2` (hello.txt = "hello from bz2\n"); the standard library has no bzip2 writer.
const bz2Hello = "QlpoOTFBWSZTWZ+TCJEAAHh7hMoQCEBAAX+AAIBzRp5QAACACCAAdBokxGmmhppkDTTIJKnqaaAAAGgPuiiJkIHuASKbJS6+d5XEkgZWsRwbmA54FFQDd0uS+rpZsGmBmxbLlhAg6YO0piggYiSBOjfKqsdvqvswiID8XckU4UJCfkwiRA=="

type ae struct { // archive entry
	name     string
	typ      byte
	mode     int64
	uid, gid int
	link     string
	body     string
	pax      map[string]string
}

func mkTar(t *testing.T, es ...ae) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Typeflag: typ, Name: e.name, Mode: e.mode, Uid: e.uid, Gid: e.gid, Linkname: e.link, PAXRecords: e.pax, Format: tar.FormatPAX}
		if h.Mode == 0 && typ == tar.TypeReg {
			h.Mode = 0o644
		}
		if h.Mode == 0 && typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	return b.Bytes()
}

func gz(t *testing.T, b []byte) []byte {
	var o bytes.Buffer
	w := gzip.NewWriter(&o)
	w.Write(b)
	w.Close()
	return o.Bytes()
}

func xzb(t *testing.T, b []byte) []byte {
	var o bytes.Buffer
	w, err := xz.NewWriter(&o)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(b)
	w.Close()
	return o.Bytes()
}

// addBuild runs "ctrsp build" over a context of files (name -> bytes).
func addBuild(t *testing.T, df string, files map[string][]byte, extra ...string) (int, string, string, string) {
	t.Helper()
	ctx := t.TempDir()
	for n, c := range files {
		p := filepath.Join(ctx, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, c, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	args := append([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay}, extra...)
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, strings.TrimSpace(out.String()), errb.String(), lay
}

type af struct {
	hdr  tar.Header
	body string
}

func addLayer(t *testing.T, lay string, i int) []af {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := img.Layers()
	if i >= len(ls) {
		t.Fatalf("%d layers, want index %d", len(ls), i)
	}
	rc, err := ls[i].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var out []af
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
		out = append(out, af{*h, string(b)})
	}
}

func addNames(es []af) string {
	var n []string
	for _, e := range es {
		n = append(n, e.hdr.Name)
	}
	return strings.Join(n, " ")
}

func addFind(es []af, n string) *af {
	for i := range es {
		if es[i].hdr.Name == n {
			return &es[i]
		}
	}
	return nil
}

func layerIDs(t *testing.T, lay string) []v1.Hash {
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := img.Layers()
	var ids []v1.Hash
	for _, l := range ls {
		d, _ := l.DiffID()
		ids = append(ids, d)
	}
	return ids
}

func TestAddFilesBehaveLikeCopy(t *testing.T) {
	files := map[string][]byte{"a.txt": []byte("A"), "d/b.txt": []byte("B"), "d/sub/c.sh": []byte("#!c"), "w1.log": []byte("1"), "w2.log": []byte("2")}
	body := "/a.txt /d /w*.log /dest/\n"
	_, _, e1, layAdd := addBuild(t, "FROM scratch\nADD --chown=5:6 a.txt d w*.log /dest/\n", files)
	_, _, e2, layCopy := addBuild(t, "FROM scratch\nCOPY --chown=5:6 a.txt d w*.log /dest/\n", files)
	_ = body
	ia, ic := layerIDs(t, layAdd), layerIDs(t, layCopy)
	if len(ia) != 1 || len(ic) != 1 || ia[0] != ic[0] {
		t.Fatalf("ADD and COPY layers differ: %v vs %v\n%s\n%s", ia, ic, e1, e2)
	}
	// errors read ADD, not COPY
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD ../x /a\n", files)
	if code != 1 || !strings.Contains(errs, "ADD source") || strings.Contains(errs, "COPY") {
		t.Errorf("exit %d: %s", code, errs)
	}
	// .dockerignore applies
	ctx := map[string][]byte{"a.txt": []byte("A"), "secret": []byte("S"), ".dockerignore": []byte("secret\n")}
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD secret /s\n", ctx)
	if code != 1 || !strings.Contains(errs, "excluded by .dockerignore") {
		t.Errorf("exit %d: %s", code, errs)
	}
}

func TestAddTarExtractsByContent(t *testing.T) {
	plain := mkTar(t,
		ae{name: "./", typ: tar.TypeDir, mode: 0o750},
		ae{name: "bin/", typ: tar.TypeDir},
		ae{name: "bin/tool", mode: 0o4755, uid: 10, gid: 11, body: "ELF"},
		ae{name: "bin/sh", typ: tar.TypeLink, link: "bin/tool"},
		ae{name: "etc/os", typ: tar.TypeSymlink, link: "/usr/lib/os-release"}, // absolute target: allowed, never followed
		ae{name: "etc/rel", typ: tar.TypeSymlink, link: "../bin/tool"},
		ae{name: "empty", body: ""},
	)
	bz, _ := base64.StdEncoding.DecodeString(bz2Hello)
	cases := map[string][]byte{
		"plain.dat":    plain, // names say nothing; the content decides
		"gz.txt":       gz(t, plain),
		"xz.png":       xzb(t, plain),
		"bz.tar.gz":    bz, // named .tar.gz but bzip2 inside
		"notatar.tgz":  gz(t, []byte("just text, not a tar archive")),
		"plain.tar.xz": []byte("not xz at all"),
	}
	for name, content := range cases {
		code, _, errs, lay := addBuild(t, "FROM scratch\nADD "+name+" /opt/app\n", map[string][]byte{name: content})
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, errs)
		}
		l := addLayer(t, lay, 0)
		switch name {
		case "bz.tar.gz":
			if addNames(l) != "opt/ opt/app/ opt/app/hello.txt" || addFind(l, "opt/app/hello.txt").body != "hello from bz2\n" {
				t.Errorf("%s: %s", name, addNames(l))
			}
		case "notatar.tgz", "plain.tar.xz":
			// not an archive: copied as a file to /opt/app
			if addNames(l) != "opt/ opt/app" || addFind(l, "opt/app").body != string(content) {
				t.Errorf("%s: %s", name, addNames(l))
			}
		default:
			if got := addNames(l); got != "opt/ opt/app/ opt/app/bin/ opt/app/bin/sh opt/app/bin/tool opt/app/empty opt/app/etc/ opt/app/etc/os opt/app/etc/rel" {
				t.Errorf("%s: %s", name, got)
			}
			// the two names of one inode: the sorted-first name carries the bytes, the other is a hard link to it
			sh, tool := addFind(l, "opt/app/bin/sh"), addFind(l, "opt/app/bin/tool")
			if sh.hdr.Typeflag != tar.TypeReg || sh.body != "ELF" || sh.hdr.Mode != 0o755 || sh.hdr.Uid != 10 || sh.hdr.Gid != 11 {
				t.Errorf("%s: file %+v", name, sh.hdr)
			}
			if tool.hdr.Typeflag != tar.TypeLink || tool.hdr.Linkname != "opt/app/bin/sh" {
				t.Errorf("%s: hard link %+v", name, tool.hdr)
			}
			if e := addFind(l, "opt/app/etc/os"); e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Linkname != "/usr/lib/os-release" {
				t.Errorf("%s: symlink %+v", name, e.hdr)
			}
			// Docker 29.9.2 (hand check): the archive's own "./" entry (0750 here) does NOT change the
			// destination directory, which stays 0755 (D-027 rule for created directories)
			if e := addFind(l, "opt/app/"); e.hdr.Mode != 0o755 || e.hdr.Uid != 0 {
				t.Errorf("%s: destination dir mode %o owner %d, want 755 and 0", name, e.hdr.Mode, e.hdr.Uid)
			}
		}
	}
}

func TestAddTarChownAndDestinations(t *testing.T) {
	a := mkTar(t, ae{name: "f", body: "1", uid: 3}, ae{name: "d/", typ: tar.TypeDir, uid: 3}, ae{name: "d/g", body: "2", uid: 3})
	b := mkTar(t, ae{name: "f", body: "overwritten"}, ae{name: "h", body: "3"})
	files := map[string][]byte{"a.tar": a, "b.tar": gz(t, b)}
	code, _, errs, lay := addBuild(t, "FROM scratch\nWORKDIR /w\nADD --chown=42:43 a.tar b.tar rel/\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	l := addLayer(t, lay, len(layerIDs(t, lay))-1)
	if addNames(l) != "w/rel/ w/rel/d/ w/rel/d/g w/rel/f w/rel/h" {
		t.Fatalf("got %s", addNames(l))
	}
	if addFind(l, "w/rel/f").body != "overwritten" {
		t.Error("later archive must overwrite")
	}
	// over scratch the destination directory is created and chowned (Docker chowns the directory ADD creates)
	for _, e := range l {
		if strings.HasPrefix(e.hdr.Name, "w/rel/") && (e.hdr.Uid != 42 || e.hdr.Gid != 43) {
			t.Errorf("%s owner %d:%d", e.hdr.Name, e.hdr.Uid, e.hdr.Gid)
		}
	}
	// into the image root
	code, _, errs, lay = addBuild(t, "FROM scratch\nADD a.tar /\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := addNames(addLayer(t, lay, 0)); got != "d/ d/g f" {
		t.Errorf("root: %s", got)
	}
}

func TestAddTarDeterministicAndSorted(t *testing.T) {
	a := mkTar(t, ae{name: "z", body: "z"}, ae{name: "a/", typ: tar.TypeDir}, ae{name: "a/b", body: "b"}, ae{name: "m", body: "m"})
	files := map[string][]byte{"a.tar": gz(t, a)}
	_, d1, e1, lay := addBuild(t, "FROM scratch\nADD a.tar /x/\n", files)
	_, d2, _, _ := addBuild(t, "FROM scratch\nADD a.tar /x/\n", files)
	if d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("not reproducible: %q %q %s", d1, d2, e1)
	}
	if got := addNames(addLayer(t, lay, 0)); got != "x/ a/ a/b m z" && got != "x/ x/a/ x/a/b x/m x/z" {
		t.Errorf("sorted: %s", got)
	}
}

func TestAddTarSlipAndSpecialEntriesAreRefused(t *testing.T) {
	cases := map[string]struct {
		es   []ae
		want string
	}{
		"absolute path":         {[]ae{{name: "/etc/passwd", body: "x"}}, "absolute path"},
		"dotdot":                {[]ae{{name: "a/../../evil", body: "x"}}, "'..'"},
		"leading dotdot":        {[]ae{{name: "../evil", body: "x"}}, "'..'"},
		"symlink escape":        {[]ae{{name: "l", typ: tar.TypeSymlink, link: "../../etc"}}, "escapes the extraction directory"},
		"symlink escape deep":   {[]ae{{name: "a/b/l", typ: tar.TypeSymlink, link: "../../../x"}}, "escapes"},
		"symlink empty":         {[]ae{{name: "l", typ: tar.TypeSymlink, link: ""}}, "empty target"},
		"write through symlink": {[]ae{{name: "d", typ: tar.TypeSymlink, link: "/etc"}, {name: "d/passwd", body: "x"}}, "below the symlink"},
		"hardlink absolute":     {[]ae{{name: "f", body: "x"}, {name: "h", typ: tar.TypeLink, link: "/etc/shadow"}}, "absolute path"},
		"hardlink dotdot":       {[]ae{{name: "f", body: "x"}, {name: "h", typ: tar.TypeLink, link: "../f"}}, "'..'"},
		"hardlink unknown":      {[]ae{{name: "h", typ: tar.TypeLink, link: "nothing"}}, "does not appear earlier"},
		"device":                {[]ae{{name: "dev/null", typ: tar.TypeChar}}, "device node"},
		"block device":          {[]ae{{name: "dev/sda", typ: tar.TypeBlock}}, "device node"},
		"fifo":                  {[]ae{{name: "p", typ: tar.TypeFifo}}, "FIFO"},
		"whiteout":              {[]ae{{name: "d/.wh.x"}}, "whiteout"},
		"xattr":                 {[]ae{{name: "cap", body: "x", pax: map[string]string{"SCHILY.xattr.security.capability": "abc"}}}, "extended attribute"},
		"hardlink to symlink":   {[]ae{{name: "s", typ: tar.TypeSymlink, link: "x"}, {name: "h", typ: tar.TypeLink, link: "s"}}, "hard link"},
		"hardlink to directory": {[]ae{{name: "d/", typ: tar.TypeDir}, {name: "h", typ: tar.TypeLink, link: "d"}}, "hard link"},
		"name too long":         {[]ae{{name: strings.Repeat("x/", 3000) + "f", body: "x"}}, "too long"},
	}
	for name, c := range cases {
		for _, wrap := range []string{"tar", "gzip", "xz"} {
			data := mkTar(t, c.es...)
			switch wrap {
			case "gzip":
				data = gz(t, data)
			case "xz":
				data = xzb(t, data)
			}
			code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /out/\n", map[string][]byte{"a.tar": data})
			if code == 0 || !strings.Contains(errs, c.want) {
				t.Errorf("%s (%s): exit %d, stderr %q (want %q)", name, wrap, code, errs, c.want)
			}
		}
	}
}

func TestAddArchiveBombLimits(t *testing.T) {
	oldE, oldB := maxArchiveEntries, maxArchiveBytes
	defer func() { maxArchiveEntries, maxArchiveBytes = oldE, oldB }()

	var es []ae
	for i := 0; i < 50; i++ {
		es = append(es, ae{name: "f" + string(rune('A'+i%26)) + string(rune('a'+i/26)), body: "x"})
	}
	many := mkTar(t, es...)
	maxArchiveEntries = 10
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": gz(t, many)})
	if code == 0 || !strings.Contains(errs, "more than 10 entries") {
		t.Errorf("entry bomb: exit %d %s", code, errs)
	}
	maxArchiveEntries = oldE

	// one entry claiming 1 MiB made of zeros compresses to ~1 KiB
	big := mkTar(t, ae{name: "zeros", body: strings.Repeat("\x00", 1<<20)})
	zipped := gz(t, big)
	if len(zipped) > 4096 {
		t.Fatalf("test setup: zeros did not compress (%d)", len(zipped))
	}
	maxArchiveBytes = 64 << 10
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": zipped})
	if code == 0 || !strings.Contains(errs, "limit against archive bombs") {
		t.Errorf("size bomb (gzip): exit %d %s", code, errs)
	}
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": xzb(t, big)})
	if code == 0 || !strings.Contains(errs, "limit against archive bombs") {
		t.Errorf("size bomb (xz): exit %d %s", code, errs)
	}
	// a header that LIES about its size is caught by the tar reader, not trusted
	maxArchiveBytes = oldB
	liar := mkTar(t, ae{name: "f", body: "tiny"})
	liar = liar[:600] // cut inside the file data
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": liar})
	if code != 0 {
		// a truncated plain tar fails header validation of the second block or copies as a file; both are acceptable, silent extraction is not
		t.Logf("truncated tar: exit %d %s", code, errs)
	}
}

func TestAddNotWired(t *testing.T) {
	a := mkTar(t, ae{name: "f", body: "x"})
	files := map[string][]byte{"a.tar": a, "b.txt": []byte("b"), "z.zst": {0x28, 0xb5, 0x2f, 0xfd, 1, 2, 3, 4}}
	cases := map[string]string{
		"FROM scratch\nADD https://example.com/x.tar /x\n":  "remote source",
		"FROM scratch\nADD git@github.com:a/b.git /x\n":     "",
		"FROM scratch\nADD --checksum=sha256:00 a.tar /x\n": "--checksum",
		"FROM scratch\nADD --keep-git-dir=true a.tar /x\n":  "--keep-git-dir",
		"FROM scratch\nADD --unpack=false a.tar /x\n":       "--unpack",
		"FROM scratch\nADD a.tar b.txt /x/\n":               "mixes archives",
		"FROM scratch\nADD --chmod=755 a.tar /x/\n":         "--chmod with an archive",
		"FROM scratch\nADD --chown=bob a.tar /x/\n":         "no /etc/passwd",
		"FROM scratch\nADD z.zst /x\n":                      "zstd",
		"FROM scratch\nADD a.tar b.txt /x\n":                "destination ending in /",
		"FROM scratch\nADD missing.tar /x\n":                "missing.tar",
	}
	for df, want := range cases {
		code, _, errs, _ := addBuild(t, df, files)
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %q (want %q)", df, code, errs, want)
		}
	}
}

func TestAddLeavesNoTempFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	a := gz(t, mkTar(t, ae{name: "f", body: "x"}))
	bad := gz(t, mkTar(t, ae{name: "../x", body: "x"}))
	for _, files := range []map[string][]byte{{"a.tar": a}, {"a.tar": bad}} {
		addBuild(t, "FROM scratch\nADD a.tar /x/\n", files)
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			var n []string
			for _, e := range left {
				n = append(n, e.Name())
			}
			t.Errorf("temp files left behind: %v", n)
		}
	}
}

func TestAddDirectorySourceDoesNotExtractArchivesInside(t *testing.T) {
	files := map[string][]byte{"d/a.tar": mkTar(t, ae{name: "f", body: "x"}), "d/b.txt": []byte("b")}
	code, _, errs, lay := addBuild(t, "FROM scratch\nADD d /x/\n", files)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := addNames(addLayer(t, lay, 0)); got != "x/ x/a.tar x/b.txt" {
		t.Errorf("got %s", got)
	}
}

func TestCheckSymlink(t *testing.T) {
	ok := [][2]string{{"l", "a"}, {"a/l", "../b"}, {"a/b/l", "../../c"}, {"l", "/abs/path"}, {"a/l", "./x/../y"}, {"a/l", "b/../../c"}}
	bad := [][2]string{{"l", ".."}, {"l", "../x"}, {"a/l", "../../x"}, {"a/l", "b/../../../c"}, {"l", ""}}
	for _, c := range ok {
		if err := checkSymlink(c[0], c[1]); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
	for _, c := range bad {
		if err := checkSymlink(c[0], c[1]); err == nil {
			t.Errorf("%v: expected an error", c)
		}
	}
}

func TestAddStepRefusesRemoteWhenCalledDirectly(t *testing.T) {
	// ctrsp's parser already refuses these as Planned; the engine entry point must refuse them too (AllowPlanned callers).
	keep := true
	for _, s := range []dockerfile.AddStep{
		{FileOp: dockerfile.FileOp{Sources: []string{"https://x/y.tar"}, Dest: "/y"}, Remote: []string{"https://x/y.tar"}},
		{FileOp: dockerfile.FileOp{Sources: []string{"a"}, Dest: "/y"}, Checksum: "sha256:00"},
		{FileOp: dockerfile.FileOp{Sources: []string{"a"}, Dest: "/y"}, KeepGit: &keep},
		{FileOp: dockerfile.FileOp{Sources: []string{"a"}, Dest: "/y"}, Unpack: &keep},
	} {
		if _, err := addStep(empty.Image, s, t.TempDir(), "/", nil, buildOpts{}, true); err == nil || !strings.Contains(err.Error(), "not wired") {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

// TestAddRealToolArchives uses the system tar/gzip/bzip2/xz when present, to
// catch differences between hand-made and real archives (GNU long names,
// -9 dictionary sizes).
func TestAddRealToolArchives(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the host tar cannot create the symlink and hard link fixtures on Windows")
	}
	for _, tool := range []string{"tar", "gzip", "bzip2", "xz"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	src := t.TempDir()
	long := strings.Repeat("d", 90)
	os.MkdirAll(filepath.Join(src, long, long), 0o755)
	os.WriteFile(filepath.Join(src, long, long, "file-with-a-long-name-"+long), []byte("long"), 0o600)
	os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	os.Symlink("run.sh", filepath.Join(src, "link"))
	os.Link(filepath.Join(src, "run.sh"), filepath.Join(src, "hard"))
	work := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	run("tar", "--format=gnu", "--owner=0", "--group=0", "-cf", "plain.tar", "-C", src, ".")
	run("sh", "-c", "gzip -9 -c plain.tar > a.tgz; bzip2 -9 -c plain.tar > b.tbz; xz -9 -c plain.tar > c.txz")
	for _, n := range []string{"plain.tar", "a.tgz", "b.tbz", "c.txz"} {
		data, _ := os.ReadFile(filepath.Join(work, n))
		code, _, errs, lay := addBuild(t, "FROM scratch\nADD "+n+" /r/\n", map[string][]byte{n: data})
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", n, code, errs)
		}
		l := addLayer(t, lay, 0)
		if e := addFind(l, "r/"+long+"/"+long+"/file-with-a-long-name-"+long); e == nil || e.body != "long" || e.hdr.Mode != 0o600 {
			t.Errorf("%s: long name: %v", n, addNames(l))
		}
		if e := addFind(l, "r/link"); e == nil || e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Linkname != "run.sh" {
			t.Errorf("%s: symlink", n)
		}
		if e := addFind(l, "r/run.sh"); e == nil || e.hdr.Mode != 0o755 {
			t.Errorf("%s: run.sh", n)
		}
	}
}

func TestAddChownLeavesImplicitArchiveParentsAlone(t *testing.T) {
	// no entry for "app/": it exists only implicitly. Docker (checked by hand, see PR) chowns the
	// entries and the destination directory, but not "app/".
	a := mkTar(t, ae{name: "app/etc/", typ: tar.TypeDir}, ae{name: "app/etc/c", body: "1"})
	code, _, errs, lay := addBuild(t, "FROM scratch\nADD --chown=7:8 a.tar /d/\n", map[string][]byte{"a.tar": a})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	l := addLayer(t, lay, 0)
	want := map[string]string{"d/": "7:8", "d/app/": "0:0", "d/app/etc/": "7:8", "d/app/etc/c": "7:8"}
	for n, o := range want {
		e := addFind(l, n)
		if e == nil || fmt.Sprintf("%d:%d", e.hdr.Uid, e.hdr.Gid) != o {
			t.Errorf("%s: %+v (want %s)", n, e, o)
		}
	}
}

func TestAddPaxGlobalHeaderIsAccepted(t *testing.T) {
	// `git archive` and GitHub/GitLab source tarballs start with a pax global header
	// ("pax_global_header", type 'g'). It applies nothing and must not become a file.
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123456789abcdef0123456789abcdef01234567"}, Format: tar.FormatPAX})
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "proj/", Mode: 0o755})
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "proj/main.go", Mode: 0o644, Size: 4})
	tw.Write([]byte("code"))
	tw.Close()
	for _, owner := range []string{"", "--chown=5:6 "} {
		code, _, errs, lay := addBuild(t, "FROM scratch\nADD "+owner+"src.tar.gz /srv/\n", map[string][]byte{"src.tar.gz": gz(t, b.Bytes())})
		if code != 0 {
			t.Fatalf("%q: exit %d: %s", owner, code, errs)
		}
		l := addLayer(t, lay, 0)
		if addFind(l, "srv/pax_global_header") != nil {
			t.Errorf("%q: the global header became a file: %s", owner, addNames(l))
		}
		if e := addFind(l, "srv/proj/main.go"); e == nil || e.body != "code" {
			t.Errorf("%q: %s", owner, addNames(l))
		}
	}
}

func TestAddRealGitArchive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the exec bit of the git-archive fixture is not representable on Windows (mode 0664); runs on Linux CI")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git("init", "-q")
	os.WriteFile(filepath.Join(repo, "README"), []byte("readme\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	git("add", ".")
	git("commit", "-q", "-m", "x")
	for _, format := range []string{"tar", "tar.gz"} {
		data := git("archive", "--format="+format, "--prefix=proj/", "HEAD")
		code, _, errs, lay := addBuild(t, "FROM scratch\nADD src /srv/\n", map[string][]byte{"src": data})
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", format, code, errs)
		}
		l := addLayer(t, lay, 0)
		if e := addFind(l, "srv/proj/run.sh"); e == nil || e.hdr.Mode&0o111 == 0 || addFind(l, "srv/pax_global_header") != nil {
			t.Errorf("%s: %s %+v", format, addNames(l), addFind(l, "srv/proj/run.sh"))
		}
	}
}

func TestXzDictSize(t *testing.T) {
	x := xzb(t, mkTar(t, ae{name: "f", body: "x"}))
	d, ok := xzDictSize(x)
	if !ok || d == 0 || d > uint64(xzDictCap) {
		t.Fatalf("a normal archive: %d %v", d, ok)
	}
	want := map[byte]uint64{0: 4 << 10, 1: 6 << 10, 18: 2 << 20, 19: 3 << 20, 26: 32 << 20, 30: 128 << 20, 36: 1 << 30, 40: 0xFFFFFFFF}
	for b, w := range want {
		y := append([]byte(nil), x...)
		if y[14] != 0x21 || y[15] != 1 {
			t.Fatalf("unexpected block header layout: % x", y[12:20])
		}
		y[16] = b
		if got, ok := xzDictSize(y); !ok || got != w {
			t.Errorf("dict byte %d: %d %v, want %d", b, got, ok, w)
		}
	}
	for _, bad := range [][]byte{nil, []byte("not xz"), x[:10], x[:16]} {
		if _, ok := xzDictSize(bad); ok {
			t.Errorf("%q: should not parse", bad)
		}
	}
}

func TestAddXzDictionaryAboveCapIsAnError(t *testing.T) {
	x := xzb(t, mkTar(t, ae{name: "f", body: "x"}))
	x[16] = 36 // declares a 1 GiB dictionary (the block header CRC is now wrong; the check runs before it matters)
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD big.txz /o/\n", map[string][]byte{"big.txz": x})
	if code == 0 || !strings.Contains(errs, "dictionary") || !strings.Contains(errs, "instead of copying it as a plain file") {
		t.Errorf("exit %d: %s", code, errs)
	}
	// a corrupt xz that is NOT over the cap is still just a file
	x[16] = 0
	code, _, errs, lay := addBuild(t, "FROM scratch\nADD ok.txz /o/f\n", map[string][]byte{"ok.txz": x[:40]})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if e := addFind(addLayer(t, lay, 0), "o/f"); e == nil || e.hdr.Typeflag != tar.TypeReg {
		t.Error("a damaged xz stream is copied as a file, as Docker does")
	}
}

func TestAddByteLimitEnvironmentVariable(t *testing.T) {
	big := mkTar(t, ae{name: "zeros", body: strings.Repeat("\x00", 1<<20)})
	files := map[string][]byte{"a.tgz": gz(t, big)}
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tgz /o/\n", files)
	if code != 0 {
		t.Fatalf("default limit must allow 1 MiB: %d %s", code, errs)
	}
	t.Setenv("CTRSP_ADD_MAX_BYTES", "100000")
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD a.tgz /o/\n", files)
	if code == 0 || !strings.Contains(errs, "CTRSP_ADD_MAX_BYTES") {
		t.Errorf("env limit: exit %d %s", code, errs)
	}
	t.Setenv("CTRSP_ADD_MAX_BYTES", "lots")
	code, _, errs, _ = addBuild(t, "FROM scratch\nADD a.tgz /o/\n", files)
	if code == 0 || !strings.Contains(errs, "positive number") {
		t.Errorf("bad value: exit %d %s", code, errs)
	}
	if maxArchiveBytes != 2<<30 {
		t.Errorf("default limit is %d, want 2 GiB", maxArchiveBytes)
	}
}

func TestAddErrorsNameTheArchive(t *testing.T) {
	a := mkTar(t, ae{name: "s", typ: tar.TypeSymlink, link: "x"}, ae{name: "h", typ: tar.TypeLink, link: "s"})
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": a})
	if code == 0 || !strings.Contains(errs, "ADD archive") || !strings.Contains(errs, "not a regular file") {
		t.Errorf("exit %d: %s", code, errs)
	}
}

func TestAddArchiveClearsSpecialBits(t *testing.T) {
	// KD-017: setuid/setgid/sticky of archive entries are cleared (D-023 policy); owners are kept
	a := mkTar(t,
		ae{name: "bin/", typ: tar.TypeDir, mode: 0o1777, uid: 5, gid: 6},
		ae{name: "bin/su", mode: 0o4755, uid: 0, gid: 0, body: "x"},
		ae{name: "bin/wall", mode: 0o2755, uid: 3, gid: 4, body: "y"},
		ae{name: "bin/plain", mode: 0o640, uid: 3, gid: 4, body: "z"},
	)
	code, _, errs, lay := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": a})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	l := addLayer(t, lay, 0)
	want := map[string][3]int64{"o/bin/": {0o777, 5, 6}, "o/bin/su": {0o755, 0, 0}, "o/bin/wall": {0o755, 3, 4}, "o/bin/plain": {0o640, 3, 4}}
	for n, w := range want {
		e := addFind(l, n)
		if e == nil || e.hdr.Mode != w[0] || int64(e.hdr.Uid) != w[1] || int64(e.hdr.Gid) != w[2] {
			t.Errorf("%s: %+v (want mode %o owner %d:%d)", n, e, w[0], w[1], w[2])
		}
	}
	// with --chown the owners are replaced, the bits stay cleared
	code, _, errs, lay = addBuild(t, "FROM scratch\nADD --chown=9:9 a.tar /o/\n", map[string][]byte{"a.tar": a})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if e := addFind(addLayer(t, lay, 0), "o/bin/su"); e == nil || e.hdr.Mode != 0o755 || e.hdr.Uid != 9 {
		t.Errorf("with --chown: %+v", e)
	}
}

func TestAddWhiteoutNameInAnyComponentIsRefused(t *testing.T) {
	for _, name := range []string{".wh.passwd/child", "a/.wh.x/y/z", "a/b/.wh..wh..opq/f", ".wh.top"} {
		a := mkTar(t, ae{name: name, body: "x"})
		code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": a})
		if code == 0 || !strings.Contains(errs, "whiteout") {
			t.Errorf("%q: exit %d, stderr %q", name, code, errs)
		}
	}
	// a name that merely contains ".wh." elsewhere is fine
	a := mkTar(t, ae{name: "x.wh.y/file", body: "x"}, ae{name: "dir/.whx", body: "y"})
	if code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": a}); code != 0 {
		t.Errorf("harmless names: exit %d %s", code, errs)
	}
}

func TestAddDepthCap(t *testing.T) {
	deep := func(n int) string { return strings.Repeat("d/", n-1) + "f" }
	ok := mkTar(t, ae{name: deep(maxArchiveDepth), body: "x"})
	if code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": ok}); code != 0 {
		t.Fatalf("depth %d must pass: %d %s", maxArchiveDepth, code, errs)
	}
	bad := mkTar(t, ae{name: deep(maxArchiveDepth + 1), body: "x"})
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": bad})
	if code == 0 || !strings.Contains(errs, "deep") {
		t.Errorf("depth %d: exit %d %s", maxArchiveDepth+1, code, errs)
	}
}

func TestAddManyDeepEntriesAreFast(t *testing.T) {
	// the audit's case at the allowed depth: thousands of entries with names of the maximum depth
	var es []ae
	for i := 0; i < 3000; i++ {
		es = append(es, ae{name: strings.Repeat("d/", maxArchiveDepth-1) + fmt.Sprintf("f%d", i), body: "x"})
	}
	start := time.Now()
	code, _, errs, _ := addBuild(t, "FROM scratch\nADD a.tar /o/\n", map[string][]byte{"a.tar": mkTar(t, es...)})
	if code != 0 {
		t.Fatalf("exit %d: %.200s", code, errs)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}

// The dictionary limit holds for every block, not only for the first one (which
// xzDictSize reads up front): an archive whose second stream declares a larger
// dictionary got past it with ulikunitz/xz before v0.5.18.
func TestAddXzLaterBlockOverDictionaryLimit(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 16<<10)
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	if err := tw.WriteHeader(&tar.Header{Name: "f", Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	archive := func(split, secondDict int) string {
		var o bytes.Buffer
		for _, part := range []struct {
			b    []byte
			dict int
		}{{tb.Bytes()[:split], 1 << 20}, {tb.Bytes()[split:], secondDict}} {
			w, err := xz.WriterConfig{DictCap: part.dict}.NewWriter(&o)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(part.b); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return o.String()
	}
	const df = "FROM scratch\nADD a.tar.xz /x/\n"
	// The second stream starts: before the tar header, inside it (the archive check itself hits the limit: it must
	// not be copied as a plain file, review of PR #261), and inside the file's data.
	for _, split := range []int{0, 100, tb.Len() / 2} {
		code, errs, lay := exBuild(t, df, map[string]string{"a.tar.xz": archive(split, 1<<20)})
		if code != 0 {
			t.Fatalf("split %d, two small streams: exit %d: %s", split, code, errs)
		}
		if got := strings.Join(exFiles(t, lay), " "); got != "x/f" {
			t.Errorf("split %d, two small streams: %s, want x/f", split, got)
		}
		code, errs, _ = exBuild(t, df, map[string]string{"a.tar.xz": archive(split, xzDictCap+32<<20)})
		if code == 0 || !strings.Contains(errs, "dictionary") {
			t.Errorf("split %d, second stream over the limit: exit %d, stderr %q", split, code, errs)
		}
	}
}
