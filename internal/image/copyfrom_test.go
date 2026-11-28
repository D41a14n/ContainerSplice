package image

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// cfEnt is one entry of a hand-made layer.
type cfEnt struct {
	name     string
	typ      byte // 0 = regular file
	mode     int64
	uid, gid int
	link     string
	body     string
	pax      map[string]string
}

func cfLayer(t *testing.T, es []cfEnt) v1.Layer {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Typeflag: typ, Name: e.name, Mode: e.mode, Uid: e.uid, Gid: e.gid, Linkname: e.link, Format: tar.FormatPAX, PAXRecords: e.pax}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if h.Mode == 0 && typ != tar.TypeSymlink {
			h.Mode = 0o644
			if typ == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	data := b.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func cfImage(t *testing.T, layers ...[]cfEnt) v1.Image {
	t.Helper()
	img := v1.Image(empty.Image)
	for _, l := range layers {
		var err error
		img, err = mutate.AppendLayers(img, cfLayer(t, l))
		if err != nil {
			t.Fatal(err)
		}
	}
	return img
}

type cfOut struct {
	hdr  tar.Header
	body string
}

// cfTop returns the entries of the top layer of img in tar order.
func cfTop(t *testing.T, img v1.Image) []cfOut {
	t.Helper()
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := ls[len(ls)-1].Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var out []cfOut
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
		out = append(out, cfOut{*h, string(b)})
	}
}

func cfNames(es []cfOut) string {
	var n []string
	for _, e := range es {
		n = append(n, e.hdr.Name)
	}
	return strings.Join(n, " ")
}

func cfGet(es []cfOut, name string) *cfOut {
	for i := range es {
		if es[i].hdr.Name == name {
			return &es[i]
		}
	}
	return nil
}

func cfCopy(t *testing.T, src v1.Image, specs []FromSpec, opts FromOptions) ([]cfOut, v1.Image) {
	t.Helper()
	v, err := NewView(src)
	if err != nil {
		t.Fatal(err)
	}
	img, err := AppendFrom(empty.Image, v, specs, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Release(img) })
	return cfTop(t, img), img
}

func cfCopyErr(t *testing.T, src v1.Image, specs []FromSpec, opts FromOptions) error {
	t.Helper()
	v, err := NewView(src)
	if err != nil {
		return err
	}
	img, err := AppendFrom(empty.Image, v, specs, opts)
	if err == nil {
		Release(img)
	}
	return err
}

func TestViewWhiteout(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "etc/", typ: tar.TypeDir}, {name: "etc/a", body: "A"}, {name: "etc/b", body: "B"}, {name: "etc/sub/", typ: tar.TypeDir}, {name: "etc/sub/c", body: "C"}},
		[]cfEnt{{name: "etc/.wh.a"}, {name: "etc/.wh.sub"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/etc", Dest: "/out"}}, FromOptions{})
	if cfNames(got) != "out/ out/b" {
		t.Errorf("got %s", cfNames(got))
	}
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/etc/a", Dest: "/x"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("whited-out file must not be found, got %v", err)
	}
}

func TestViewWhiteoutAndNewFileInSameLayer(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "x", body: "old"}},
		[]cfEnt{{name: "x", body: "new"}, {name: ".wh.x"}}, // whiteouts only act on lower layers
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "x", Dest: "/x"}}, FromOptions{})
	if e := cfGet(got, "x"); e == nil || e.body != "new" {
		t.Errorf("got %+v", got)
	}
}

func TestViewOpaqueDirectory(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "d/", typ: tar.TypeDir, mode: 0o700}, {name: "d/old", body: "o"}, {name: "d/sub/", typ: tar.TypeDir}, {name: "d/sub/deep", body: "x"}, {name: "keep", body: "k"}},
		[]cfEnt{{name: "d/", typ: tar.TypeDir, mode: 0o750}, {name: "d/new", body: "n"}, {name: "d/.wh..wh..opq"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/", Dest: "/r"}}, FromOptions{})
	if cfNames(got) != "r/ r/d/ r/d/new r/keep" {
		t.Errorf("got %s", cfNames(got))
	}
	if d := cfGet(got, "r/d/"); d.hdr.Mode != 0o750 {
		t.Errorf("dir mode %o, want 750 (upper layer wins)", d.hdr.Mode)
	}
}

func TestViewOpaqueTarOrderDoesNotMatter(t *testing.T) {
	// the marker comes AFTER the new sibling in the tar
	src := cfImage(t,
		[]cfEnt{{name: "d/old", body: "o"}},
		[]cfEnt{{name: "d/new", body: "n"}, {name: "d/.wh..wh..opq"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/d", Dest: "/d"}}, FromOptions{})
	if cfNames(got) != "d/ d/new" {
		t.Errorf("got %s", cfNames(got))
	}
}

func TestViewOverwriteAndMetadata(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "bin/tool", mode: 0o755, uid: 1, gid: 2, body: "v1"}},
		[]cfEnt{{name: "bin/tool", mode: 0o4755, uid: 10, gid: 20, body: "v2-longer"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/bin/tool", Dest: "/usr/bin/tool"}}, FromOptions{})
	e := cfGet(got, "usr/bin/tool")
	if e == nil || e.body != "v2-longer" || e.hdr.Mode != 0o4755 || e.hdr.Uid != 10 || e.hdr.Gid != 20 {
		t.Fatalf("got %+v", e)
	}
	if p := cfGet(got, "usr/bin/"); p == nil || p.hdr.Mode != 0o755 || p.hdr.Uid != 0 {
		t.Errorf("implicit parent: %+v", p)
	}
}

func TestViewTypeChanges(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "a/", typ: tar.TypeDir}, {name: "a/child", body: "c"}, {name: "f", body: "file"}, {name: "s", body: "will be a symlink"}},
		[]cfEnt{{name: "a", body: "now a file"}, {name: "f/", typ: tar.TypeDir}, {name: "f/inside", body: "i"}, {name: "s", typ: tar.TypeSymlink, link: "f"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/", Dest: "/r"}}, FromOptions{})
	if cfNames(got) != "r/ r/a r/f/ r/f/inside r/s" {
		t.Fatalf("got %s", cfNames(got))
	}
	if cfGet(got, "r/a").body != "now a file" || cfGet(got, "r/s").hdr.Linkname != "f" {
		t.Errorf("content: %+v", got)
	}
}

func TestViewImplicitParents(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "a/b/c/file", body: "x"}})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/a", Dest: "/a"}}, FromOptions{})
	if cfNames(got) != "a/ a/b/ a/b/c/ a/b/c/file" {
		t.Errorf("got %s", cfNames(got))
	}
}

func TestViewHardlinks(t *testing.T) {
	src := cfImage(t, []cfEnt{
		{name: "bin/", typ: tar.TypeDir},
		{name: "bin/busybox", mode: 0o755, body: "ELF-bytes"},
		{name: "bin/sh", typ: tar.TypeLink, link: "bin/busybox"},
		{name: "bin/ls", typ: tar.TypeLink, link: "/bin/sh"}, // link to a link
		{name: "other", body: "o"},
	})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/bin", Dest: "/bin"}}, FromOptions{})
	if cfNames(got) != "bin/ bin/busybox bin/ls bin/sh" {
		t.Fatalf("got %s", cfNames(got))
	}
	// the sorted-first name owns the bytes, the others are hard links to it
	if e := cfGet(got, "bin/busybox"); e.hdr.Typeflag != tar.TypeReg || e.body != "ELF-bytes" || e.hdr.Mode != 0o755 {
		t.Errorf("busybox: %+v", e)
	}
	for _, n := range []string{"bin/ls", "bin/sh"} {
		e := cfGet(got, n)
		if e.hdr.Typeflag != tar.TypeLink || e.hdr.Linkname != "bin/busybox" || e.body != "" {
			t.Errorf("%s: %+v", n, e)
		}
	}
	// copying only the link must produce a regular file with the content
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/bin/ls", Dest: "/tool"}}, FromOptions{})
	if e := cfGet(got, "tool"); e == nil || e.hdr.Typeflag != tar.TypeReg || e.body != "ELF-bytes" || e.hdr.Mode != 0o755 {
		t.Errorf("single link: %+v", got)
	}
}

func TestViewHardlinkSemanticsAreByInodeAtApplyTime(t *testing.T) {
	// the link was made in layer 1; layer 2 replaces the target by NAME.
	// The link still points at the old inode (old content).
	src := cfImage(t,
		[]cfEnt{{name: "t", body: "old"}, {name: "l", typ: tar.TypeLink, link: "t"}},
		[]cfEnt{{name: "t", body: "new"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/l", Dest: "/l"}, {Src: "/t", Dest: "/t"}}, FromOptions{})
	if cfGet(got, "l").body != "old" || cfGet(got, "t").body != "new" {
		t.Errorf("got %+v", got)
	}
}

func TestViewHardlinkErrors(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "d/", typ: tar.TypeDir}, {name: "l", typ: tar.TypeLink, link: "missing"}, {name: "m", typ: tar.TypeLink, link: "d"}, {name: "ok", body: "x"}})
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/ok", Dest: "/ok"}}, FromOptions{}); err != nil {
		t.Errorf("an unrelated broken link must not break a copy: %v", err)
	}
	for _, p := range []string{"/l", "/m"} {
		if err := cfCopyErr(t, src, []FromSpec{{Src: p, Dest: "/x"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "hard link") {
			t.Errorf("%s: want a hard link error, got %v", p, err)
		}
	}
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/", Dest: "/all"}}, FromOptions{}); err == nil {
		t.Error("copying the whole root must fail on the broken link")
	}
}

func TestViewSymlinkSources(t *testing.T) {
	src := cfImage(t, []cfEnt{
		{name: "real/", typ: tar.TypeDir, mode: 0o750, uid: 5},
		{name: "real/f", body: "F"},
		{name: "real/inner", typ: tar.TypeSymlink, link: "f"},
		{name: "real/abs", typ: tar.TypeSymlink, link: "/real/f"},
		{name: "lnk", typ: tar.TypeSymlink, link: "real"},
		{name: "chain", typ: tar.TypeSymlink, link: "/lnk/f"},
	})
	// a symlinked directory source copies the target directory's contents
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/lnk", Dest: "/d"}}, FromOptions{})
	if cfNames(got) != "d/ d/abs d/f d/inner" {
		t.Fatalf("got %s", cfNames(got))
	}
	// symlinks inside a copied directory stay symlinks, verbatim, never followed
	if e := cfGet(got, "d/abs"); e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Linkname != "/real/f" {
		t.Errorf("abs: %+v", e)
	}
	if e := cfGet(got, "d/inner"); e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Linkname != "f" || e.hdr.Mode != 0o777 {
		t.Errorf("inner: %+v", e)
	}
	if d := cfGet(got, "d/"); d.hdr.Mode != 0o755 || d.hdr.Uid != 5 {
		t.Errorf("dir metadata: %+v", d.hdr)
	}
	// a symlinked file source is followed and copied under its own name
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/chain", Dest: "/dst/", IntoDir: true}}, FromOptions{})
	if e := cfGet(got, "dst/chain"); e == nil || e.hdr.Typeflag != tar.TypeReg || e.body != "F" {
		t.Errorf("chain: %+v", got)
	}
}

func TestViewSymlinkCannotEscapeTheView(t *testing.T) {
	// A host file that an escaping symlink would reach if the view were a real directory.
	host := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(host, []byte("HOST SECRET"), 0o644)
	src := cfImage(t, []cfEnt{
		{name: "etc/", typ: tar.TypeDir},
		{name: "etc/passwd", body: "view passwd"},
		{name: "up", typ: tar.TypeSymlink, link: "../../../../../../etc/passwd"},
		{name: "hostabs", typ: tar.TypeSymlink, link: host},
		{name: "dir/", typ: tar.TypeDir},
		{name: "dir/up", typ: tar.TypeSymlink, link: "../../../../etc"},
		{name: "loop1", typ: tar.TypeSymlink, link: "loop2"},
		{name: "loop2", typ: tar.TypeSymlink, link: "loop1"},
		{name: "empty", typ: tar.TypeSymlink, link: ""},
	})
	// ".." clamps at the view root: the file is the VIEW's /etc/passwd
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/up", Dest: "/p"}}, FromOptions{})
	if e := cfGet(got, "p"); e == nil || e.body != "view passwd" {
		t.Errorf("up: %+v", got)
	}
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/dir/up/passwd", Dest: "/p2"}}, FromOptions{})
	if e := cfGet(got, "p2"); e == nil || e.body != "view passwd" {
		t.Errorf("dir/up: %+v", got)
	}
	// an absolute target is looked up in the view, never on the host
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/hostabs", Dest: "/x"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("host path must not be reachable, got %v", err)
	}
	// source paths cannot climb out either
	got, _ = cfCopy(t, src, []FromSpec{{Src: "../../etc/passwd", Dest: "/p3"}}, FromOptions{})
	if e := cfGet(got, "p3"); e == nil || e.body != "view passwd" {
		t.Errorf("../..: %+v", got)
	}
	for _, p := range []string{"/loop1", "/empty"} {
		if err := cfCopyErr(t, src, []FromSpec{{Src: p, Dest: "/x"}}, FromOptions{}); err == nil {
			t.Errorf("%s: expected an error", p)
		}
	}
}

func TestViewHostileLayerNames(t *testing.T) {
	for _, n := range []string{"../evil", "a/../../evil", "a/b/../../../x"} {
		src := cfImage(t, []cfEnt{{name: n, body: "x"}})
		if _, err := NewView(src); err == nil || !strings.Contains(err.Error(), "'..'") {
			t.Errorf("%q: want a '..' error, got %v", n, err)
		}
	}
	// destination traversal is refused too
	src := cfImage(t, []cfEnt{{name: "f", body: "x"}})
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/f", Dest: "/a/../../x"}}, FromOptions{}); err == nil {
		t.Error("destination with '..' must fail")
	}
}

func TestViewEntryBelowSymlinkIsInert(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "link", typ: tar.TypeSymlink, link: "/real"}, {name: "real/", typ: tar.TypeDir}},
		[]cfEnt{{name: "link/x", body: "sneaky"}},
	)
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/real", Dest: "/r"}}, FromOptions{}); err != nil {
		t.Fatalf("unrelated copy must work: %v", err)
	}
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/", Dest: "/r"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("copying the whole root must fail loudly, got %v", err)
	}
}

func TestViewUnsupportedEntriesFailOnlyWhenSelected(t *testing.T) {
	src := cfImage(t, []cfEnt{
		{name: "dev/", typ: tar.TypeDir},
		{name: "dev/null", typ: tar.TypeChar},
		{name: "dev/fifo", typ: tar.TypeFifo},
		{name: "cap", body: "x", pax: map[string]string{"SCHILY.xattr.security.capability": "abc"}},
		{name: "ok", body: "fine", pax: map[string]string{"comment": "benign"}},
	})
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/ok", Dest: "/ok"}}, FromOptions{}); err != nil {
		t.Errorf("ok: %v", err)
	}
	for _, p := range []string{"/dev", "/dev/null", "/dev/fifo", "/cap"} {
		if err := cfCopyErr(t, src, []FromSpec{{Src: p, Dest: "/x"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "not wired") {
			t.Errorf("%s: want 'not wired', got %v", p, err)
		}
	}
}

func TestAppendFromOwnerAndMode(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "d/", typ: tar.TypeDir, mode: 0o700, uid: 7}, {name: "d/f", mode: 0o4755, uid: 7, gid: 8, body: "x"}, {name: "d/l", typ: tar.TypeSymlink, link: "f"}})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/d", Dest: "/d"}}, FromOptions{Owner: &[2]int{42, 43}})
	for _, n := range []string{"d/", "d/f", "d/l"} {
		if e := cfGet(got, n); e.hdr.Uid != 42 || e.hdr.Gid != 43 {
			t.Errorf("%s owner %d:%d", n, e.hdr.Uid, e.hdr.Gid)
		}
	}
	if e := cfGet(got, "d/f"); e.hdr.Mode != 0o4755 {
		t.Errorf("mode without --chmod must be kept incl. setuid, got %o", e.hdr.Mode)
	}
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/d/f", Dest: "/f"}}, FromOptions{Mode: 0o600})
	if e := cfGet(got, "f"); e.hdr.Mode != 0o600 {
		t.Errorf("chmod: %o", e.hdr.Mode)
	}
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/d", Dest: "/d"}}, FromOptions{Mode: 0o600}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("--chmod with a directory source must fail loudly, got %v", err)
	}
}

func TestAppendFromDestinations(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "etc/", typ: tar.TypeDir, mode: 0o755}, {name: "etc/a", body: "a"}, {name: "etc/b", body: "b"}})
	// directory contents into the image root: no root entry is emitted
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/etc", Dest: "/"}}, FromOptions{})
	if cfNames(got) != "a b" {
		t.Errorf("root dest: %s", cfNames(got))
	}
	// file into a directory keeps its own name; several sources
	got, _ = cfCopy(t, src, []FromSpec{{Src: "etc/a", Dest: "/x/y/", IntoDir: true}, {Src: "/etc/b", Dest: "/x/y/", IntoDir: true}}, FromOptions{})
	if cfNames(got) != "x/ x/y/ x/y/a x/y/b" {
		t.Errorf("into dir: %s", cfNames(got))
	}
	// a later spec overrides an earlier one on the same path
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/etc/a", Dest: "/t"}, {Src: "/etc/b", Dest: "/t"}}, FromOptions{})
	if len(got) != 1 || got[0].body != "b" {
		t.Errorf("override: %+v", got)
	}
	// conflicts fail
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/etc/a", Dest: "/t"}, {Src: "/etc/b", Dest: "/t/u"}}, FromOptions{}); err == nil {
		t.Error("an entry below a regular file must fail")
	}
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/etc/a", Dest: "/"}}, FromOptions{})
	if cfNames(got) != "a" {
		t.Errorf("a file to the root goes inside it: %s", cfNames(got))
	}
	if err := cfCopyErr(t, src, []FromSpec{{Src: "/nope", Dest: "/x"}}, FromOptions{}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("missing source: %v", err)
	}
	if err := cfCopyErr(t, src, nil, FromOptions{}); err == nil {
		t.Error("no specs must fail")
	}
}

func TestAppendFromKeepsHardlinksOnlyWithinTheCopy(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "a", body: "same"}, {name: "b", typ: tar.TypeLink, link: "a"}})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/a", Dest: "/a"}, {Src: "/b", Dest: "/b"}}, FromOptions{})
	if cfGet(got, "a").hdr.Typeflag != tar.TypeReg || cfGet(got, "b").hdr.Typeflag != tar.TypeLink {
		t.Errorf("got %+v", got)
	}
}

func TestAppendFromDeterministic(t *testing.T) {
	src := cfImage(t,
		[]cfEnt{{name: "z/", typ: tar.TypeDir}, {name: "z/1", body: "1"}, {name: "a", body: "a"}, {name: "h", typ: tar.TypeLink, link: "a"}},
		[]cfEnt{{name: "m/", typ: tar.TypeDir}, {name: "m/2", body: "2"}},
	)
	specs := []FromSpec{{Src: "/", Dest: "/root"}}
	v1v, _ := NewView(src)
	var digests []v1.Hash
	for i := 0; i < 3; i++ {
		v2, err := NewView(src)
		if err != nil {
			t.Fatal(err)
		}
		_ = v1v
		img, err := AppendFrom(empty.Image, v2, specs, FromOptions{Epoch: 5})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Release(img) })
		ls, _ := img.Layers()
		d, _ := ls[0].Digest()
		digests = append(digests, d)
		got := cfTop(t, img)
		for _, e := range got {
			if e.hdr.ModTime.Unix() != 5 || e.hdr.Uname != "" || e.hdr.Gname != "" {
				t.Errorf("%s: mtime/names not normalised: %+v", e.hdr.Name, e.hdr)
			}
		}
	}
	if digests[0] != digests[1] || digests[1] != digests[2] {
		t.Errorf("not deterministic: %v", digests)
	}
}

func TestAppendFromLargeFileStreams(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	big := make([]byte, 6<<20)
	rnd.Read(big)
	src := cfImage(t, []cfEnt{{name: "big.bin", mode: 0o755, body: string(big)}, {name: "small", body: "s"}})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/big.bin", Dest: "/opt/big.bin"}}, FromOptions{})
	e := cfGet(got, "opt/big.bin")
	if e == nil || sha256.Sum256([]byte(e.body)) != sha256.Sum256(big) || e.hdr.Mode != 0o755 {
		t.Fatalf("content differs: %v", e != nil)
	}
}

func TestAppendFromOnTopOfBaseAndRelease(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "f", body: "x"}})
	// a source stage that itself has a file-backed layer (what a previous stage looks like)
	dir := t.TempDir()
	writeTmp := filepath.Join(dir, "g")
	os.WriteFile(writeTmp, []byte("from context"), 0o644)
	stage1, err := AppendFiles(src, []FileSpec{{Src: writeTmp, Dest: "/g"}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewView(stage1)
	if err != nil {
		t.Fatal(err)
	}
	final, err := AppendFrom(empty.Image, v, []FromSpec{{Src: "/g", Dest: "/g"}, {Src: "/f", Dest: "/f"}}, FromOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfTop(t, final); cfGet(got, "g").body != "from context" || cfGet(got, "f").body != "x" {
		t.Errorf("got %+v", got)
	}
	// ReleaseExcept removes the stage's file layer but keeps the final one
	stageLayers, _ := stage1.Layers()
	finalLayers, _ := final.Layers()
	sp := stageLayers[len(stageLayers)-1].(*fileLayer).path
	fp := finalLayers[len(finalLayers)-1].(*fileLayer).path
	if err := ReleaseExcept(final, stage1, final); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sp); !os.IsNotExist(err) {
		t.Errorf("stage layer file should be gone: %v", err)
	}
	if _, err := os.Stat(fp); err != nil {
		t.Errorf("final layer file must stay: %v", err)
	}
	if err := Release(final); err != nil {
		t.Fatal(err)
	}
}

func TestViewMatchesOCIApplyOnAFixedExample(t *testing.T) {
	// Layered example in the style of a real base image plus app layers:
	// merged-usr symlinks, a package database rewritten twice, one directory
	// made opaque and one file whited out.
	src := cfImage(t,
		[]cfEnt{
			{name: "usr/", typ: tar.TypeDir}, {name: "usr/bin/", typ: tar.TypeDir}, {name: "usr/bin/sh", mode: 0o755, body: "sh1"},
			{name: "bin", typ: tar.TypeSymlink, link: "usr/bin"},
			{name: "var/lib/db/", typ: tar.TypeDir}, {name: "var/lib/db/status", body: "v1"}, {name: "var/lib/db/old", body: "o"},
			{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
		},
		[]cfEnt{{name: "var/lib/db/status", body: "v2"}, {name: "usr/bin/.wh.sh"}},
		[]cfEnt{{name: "var/lib/db/.wh..wh..opq"}, {name: "var/lib/db/status", body: "v3"}, {name: "usr/bin/sh", mode: 0o755, body: "sh3"}},
	)
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/bin/sh", Dest: "/sh"}, {Src: "/var/lib/db", Dest: "/db"}, {Src: "/tmp", Dest: "/tmp"}}, FromOptions{})
	want := map[string]string{"sh": "sh3", "db/status": "v3"}
	for n, b := range want {
		if e := cfGet(got, n); e == nil || e.body != b {
			t.Errorf("%s: %+v", n, e)
		}
	}
	if cfGet(got, "db/old") != nil {
		t.Error("db/old must be hidden by the opaque marker")
	}
	// the created destination directory is 0755 whatever the source mode (D-027)
	if e := cfGet(got, "tmp/"); e == nil || e.hdr.Mode != 0o755 {
		t.Errorf("created dest dir must be 0755: %+v", e)
	}
	_ = fmt.Sprint
}

// A source file selected twice must stay two independent files, while a real
// hard link pair in the source stays a pair (KD-008 review item 4).
func TestAppendFromSameSourceTwiceIsNotAHardLink(t *testing.T) {
	src := cfImage(t, []cfEnt{{name: "a", mode: 0o755, body: "same"}, {name: "b", typ: tar.TypeLink, link: "a"}, {name: "c", body: "c"}})
	got, _ := cfCopy(t, src, []FromSpec{{Src: "/c", Dest: "/x"}, {Src: "/c", Dest: "/y"}}, FromOptions{})
	for _, n := range []string{"x", "y"} {
		if e := cfGet(got, n); e == nil || e.hdr.Typeflag != tar.TypeReg || e.body != "c" {
			t.Errorf("%s must be an independent regular file: %+v", n, e)
		}
	}
	// a, selected twice, plus its real link name b: b links to the sorted-first copy, the second copy of a stays regular
	got, _ = cfCopy(t, src, []FromSpec{{Src: "/a", Dest: "/d1"}, {Src: "/a", Dest: "/d2"}, {Src: "/b", Dest: "/d3"}}, FromOptions{})
	if e := cfGet(got, "d1"); e.hdr.Typeflag != tar.TypeReg || e.body != "same" {
		t.Errorf("d1: %+v", e)
	}
	if e := cfGet(got, "d2"); e.hdr.Typeflag != tar.TypeReg || e.body != "same" {
		t.Errorf("d2 must be a regular copy, not a link: %+v", e)
	}
	if e := cfGet(got, "d3"); e.hdr.Typeflag != tar.TypeLink || e.hdr.Linkname != "d1" {
		t.Errorf("d3 (a real source link name) must link to d1: %+v", e)
	}
}

func TestViewDeepNamesAreLinear(t *testing.T) {
	// 3000 entries with 1000-component names (36 s with the old top-down ensureParents)
	var es []cfEnt
	for i := 0; i < 3000; i++ {
		es = append(es, cfEnt{name: strings.Repeat("d/", 999) + fmt.Sprintf("f%d", i), body: "x"})
	}
	start := time.Now()
	v, err := NewView(cfImage(t, es))
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("indexing took %s", d)
	}
	if _, e, err := v.lookup("/" + strings.Repeat("d/", 999) + "f7"); err != nil || e == nil {
		t.Errorf("lookup: %v", err)
	}
}
