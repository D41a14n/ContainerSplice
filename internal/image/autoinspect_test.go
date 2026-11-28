package image

import (
	"archive/tar"
	"path/filepath"
	"testing"
)

// D-036: AutoInspect inspects only when the layer would create directories with
// non-default owner/mode; the callback fires once; existing directories are
// never re-emitted, absent ones carry the owner.
func TestAutoInspect(t *testing.T) {
	base := baseOf(t, false, []bf{{name: "etc/", typ: tar.TypeDir, mode: 0o755}, {name: "opt/", typ: tar.TypeDir, mode: 0o755}})
	f := oneFile(t)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "x", 0o644)
	calls := 0
	opts := AppendOptions{AutoInspect: true, OnAutoInspect: func() { calls++ }}

	// plain COPY: no inspection, no callback, no parent entries
	img, err := appendT(t, base, []FileSpec{{Src: f, Dest: "/srv/conf/f"}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || find(lastLayer(t, img), "srv/") != nil {
		t.Errorf("plain COPY: calls=%d entries=%v", calls, names(lastLayer(t, img)))
	}
	// owned parents: inspected, absent parents carry the owner, existing /opt is left alone
	img, err = appendT(t, base, []FileSpec{{Src: f, Dest: "/opt/x/f", UID: 7, GID: 8}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	es := lastLayer(t, img)
	if calls != 1 || find(es, "opt/") != nil {
		t.Errorf("owned parents: calls=%d entries=%v", calls, names(es))
	}
	if e := find(es, "opt/x/"); e == nil || e.hdr.Uid != 7 || e.hdr.Gid != 8 {
		t.Errorf("created parent opt/x/: %+v", e)
	}
	// an explicit destination directory that exists in the base is not rewritten
	calls = 0
	img, err = appendT(t, base, []FileSpec{{Src: src, Dest: "/etc", UID: 7, GID: 8}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	es = lastLayer(t, img)
	if calls != 1 || find(es, "etc/") != nil || find(es, "etc/f") == nil {
		t.Errorf("existing explicit destination: calls=%d entries=%v", calls, names(es))
	}
	// without AutoInspect nothing changes (the golden path): the explicit destination is emitted
	img, err = appendT(t, base, []FileSpec{{Src: src, Dest: "/etc", UID: 7, GID: 8}}, AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if find(lastLayer(t, img), "etc/") == nil {
		t.Error("without AutoInspect the explicit destination keeps being emitted (D-021)")
	}
}
