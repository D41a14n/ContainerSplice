package image

import (
	"archive/tar"
	"errors"
	"strconv"
	"strings"
	"testing"
)

const tPasswd = "root:x:0:0:root:/root:/bin/sh\napp:x:1500:1600::/home/app:/bin/sh\n1234:x:4321:4322::/:/bin/sh\ndupe:x:1700:1700::/:/bin/sh\ndupe:x:1701:1701::/:/bin/sh\nbad:x:zz:1::/:/bin/sh\n"
const tGroup = "root:x:0:\nappgrp:x:1600:\ngrp2:x:2600:\n1600:x:9999:\n"

// Expected values are the owners docker buildx 0.30.1 gave for the same
// passwd/group files (probe of 2026-12-12, see D-134).
func TestResolveChownLikeDocker(t *testing.T) {
	files := func() (UserFiles, error) { return UserFiles{Passwd: []byte(tPasswd), Group: []byte(tGroup)}, nil }
	for _, c := range []struct {
		spec     string
		uid, gid int
	}{
		{"app", 1500, 1600},       // name only: primary group from passwd
		{"app:", 1500, 1600},      // empty group = no group
		{"app:grp2", 1500, 2600},  // name:group
		{"app:1000", 1500, 1000},  // name:number
		{"1000:grp2", 1000, 2600}, // number:name
		{"1500", 1500, 1500},      // number only: gid = uid, not the passwd entry's group
		{"1234", 1234, 1234},      // a number stays a number though a user "1234" exists
		{"0:1600", 0, 1600},       // same for a group "1600"
		{":grp2", 0, 2600},        // no user: uid 0
		{"dupe", 1700, 1700},      // first line wins
		{"7:8", 7, 8},
	} {
		uid, gid, _, err := ResolveChown(c.spec, files, ChownFallback{})
		if err != nil || uid != c.uid || gid != c.gid {
			t.Errorf("%q: got %d:%d %v, want %d:%d", c.spec, uid, gid, err, c.uid, c.gid)
		}
	}
}

func TestResolveChownErrors(t *testing.T) {
	both := func() (UserFiles, error) { return UserFiles{Passwd: []byte(tPasswd), Group: []byte(tGroup)}, nil }
	none := func() (UserFiles, error) { return UserFiles{}, nil }
	for _, c := range []struct {
		spec  string
		files func() (UserFiles, error)
		want  string
	}{
		{"nobody", both, `user "nobody" not found: it is not in /etc/passwd`},
		{"app:app", both, `group "app" not found: it is not in /etc/group`},
		{"app:nogrp", both, `group "nogrp" not found`},
		{" app", both, `user " app" not found`},
		{"app", none, "has no /etc/passwd"},
		{"0:grp2", none, "has no /etc/group"},
		{"bad", both, "no valid uid/gid"},
		{"99999999999", both, "out of range"},
		{"1:2:3", both, "expected user[:group]"},
		{"app", func() (UserFiles, error) { return UserFiles{}, errors.New("boom") }, "boom"},
	} {
		_, _, _, err := ResolveChown(c.spec, c.files, ChownFallback{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.spec, err, c.want)
		}
	}
}

func TestResolveChownNumericReadsNothing(t *testing.T) {
	for _, s := range []string{"1", "1:2", ":3", "4:", ":"} {
		if _, _, _, err := ResolveChown(s, func() (UserFiles, error) {
			t.Fatalf("%q read the image", s)
			return UserFiles{}, nil
		}, ChownFallback{User: 9, Group: 9}); err != nil {
			t.Error(s, err)
		}
	}
}

func TestReadUserFiles(t *testing.T) {
	etc := cfEnt{name: "etc/", typ: tar.TypeDir}
	for _, c := range []struct {
		name          string
		layers        [][]cfEnt
		passwd, group string // "-" = absent
		err           string
	}{
		{"single layer", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}, {name: "etc/group", body: "g1"}}}, "p1", "g1", ""},
		{"upper layer wins", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}, {name: "etc/group", body: "g1"}}, {{name: "etc/passwd", body: "p2"}}}, "p2", "g1", ""},
		{"whiteout hides lower", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}, {name: "etc/group", body: "g1"}}, {{name: "etc/.wh.group"}}}, "p1", "-", ""},
		{"etc whited out", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}}, {{name: ".wh.etc"}}}, "-", "-", ""},
		{"opaque etc, new file in same layer", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}, {name: "etc/group", body: "g1"}}, {{name: "etc/passwd", body: "p2"}, {name: "etc/.wh..wh..opq"}}}, "p2", "-", ""},
		{"opaque root", [][]cfEnt{{etc, {name: "etc/passwd", body: "p1"}}, {{name: ".wh..wh..opq"}, {name: "x", body: "x"}}}, "-", "-", ""},
		{"leading ./", [][]cfEnt{{{name: "./etc/", typ: tar.TypeDir}, {name: "./etc/passwd", body: "p1"}}}, "p1", "-", ""},
		{"absent", [][]cfEnt{{{name: "x", body: "x"}}}, "-", "-", ""},
		{"symlink", [][]cfEnt{{etc, {name: "etc/passwd", typ: tar.TypeSymlink, link: "/x"}}}, "", "", "not a regular file"},
		{"etc symlink", [][]cfEnt{{{name: "etc", typ: tar.TypeSymlink, link: "/x"}}}, "", "", "/etc is not a directory"},
	} {
		img := cfImage(t, c.layers...)
		uf, err := ReadUserFiles(img)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want %q", c.name, err, c.err)
			}
			continue
		}
		show := func(b []byte) string {
			if b == nil {
				return "-"
			}
			return string(b)
		}
		if err != nil || show(uf.Passwd) != c.passwd || show(uf.Group) != c.group {
			t.Errorf("%s: got %q %q %v, want %q %q", c.name, show(uf.Passwd), show(uf.Group), err, c.passwd, c.group)
		}
	}
}

func TestReadUserFilesNoLayers(t *testing.T) {
	uf, err := ReadUserFiles(cfImage(t))
	if err != nil || uf.Passwd != nil || uf.Group != nil {
		t.Fatalf("got %+v %v", uf, err)
	}
}

// The D-052 index path: a layer whose index holds neither file is skipped, but
// its whiteouts and opaque directories still hide the files below it.
func TestReadUserFilesIndexDecision(t *testing.T) {
	open := func() map[string]bool { return map[string]bool{"etc/passwd": true, "etc/group": true} }
	for _, c := range []struct {
		name    string
		ix      layerIndex
		touches bool
		left    int // open files after hiding (when skipped)
	}{
		{"unrelated", layerIndex{ents: map[string]baseState{"x": stOther, "etc": stDir}}, false, 2},
		{"holds passwd", layerIndex{ents: map[string]baseState{"etc/passwd": stOther}}, true, 0},
		{"etc not a dir", layerIndex{ents: map[string]baseState{"etc": stOther}}, true, 0},
		{"whiteout passwd", layerIndex{ents: map[string]baseState{}, whiteouts: []string{"etc/passwd"}}, false, 1},
		{"whiteout etc", layerIndex{ents: map[string]baseState{}, whiteouts: []string{"etc"}}, false, 0},
		{"opaque etc", layerIndex{ents: map[string]baseState{"etc": stDir}, opaque: []string{"etc"}}, false, 0},
		{"opaque root", layerIndex{ents: map[string]baseState{}, opaque: []string{""}}, false, 0},
	} {
		o := open()
		if got := indexTouchesUserFiles(&c.ix, o); got != c.touches {
			t.Errorf("%s: touches=%v", c.name, got)
			continue
		}
		if !c.touches {
			hideUserFiles(o, c.ix.opaque, c.ix.whiteouts)
			if len(o) != c.left {
				t.Errorf("%s: %d open, want %d", c.name, len(o), c.left)
			}
		}
	}
}

func TestResolveChownFallback(t *testing.T) {
	both := func() (UserFiles, error) { return UserFiles{Passwd: []byte(tPasswd), Group: []byte(tGroup)}, nil }
	none := func() (UserFiles, error) { return UserFiles{}, nil }
	for _, c := range []struct {
		spec     string
		files    func() (UserFiles, error)
		fb       ChownFallback
		uid, gid int
		warns    int
		err      string
	}{
		{"nobody", both, ChownFallback{User: 1000}, 1000, 1000, 1, ""},            // gid follows the fallback uid
		{"nobody", none, ChownFallback{User: 1000}, 1000, 1000, 1, ""},            // missing file counts as not found
		{"nobody:grp2", both, ChownFallback{User: 1000}, 1000, 2600, 1, ""},       // a found group stays
		{"app", both, ChownFallback{User: 1000, Group: 7}, 1500, 1600, 0, ""},     // nothing unknown: no warning
		{"app:nogrp", both, ChownFallback{Group: 7}, 1500, 7, 1, ""},              // fixed gid
		{"app:nogrp", both, ChownFallback{GroupPrimary: true}, 1500, 1600, 1, ""}, // primary group, as Docker
		{"5:nogrp", both, ChownFallback{GroupPrimary: true}, 5, 5, 1, ""},         // numeric user: gid = uid, as Docker
		{"nobody:nogrp", both, ChownFallback{User: 1000, GroupPrimary: true}, 1000, 1000, 2, ""},
		{"0:grp2", none, ChownFallback{Group: 7}, 0, 7, 1, ""},                     // missing /etc/group
		{"nobody", both, ChownFallback{Group: 7}, 0, 0, 0, "--unknown-user"},       // group fallback does not cover users
		{"app:nogrp", both, ChownFallback{User: 1000}, 0, 0, 0, "--unknown-group"}, // and the other way round
		{"bad", both, ChownFallback{User: 1000}, 0, 0, 0, "no valid uid/gid"},      // a broken line is never covered
		{":nogrp", both, ChownFallback{GroupPrimary: true}, 0, 0, 0, "gid 0 (root)"},
		{"0:nogrp", both, ChownFallback{GroupPrimary: true}, 0, 0, 0, "gid 0 (root)"},
		{"root:nogrp", both, ChownFallback{GroupPrimary: true}, 0, 0, 0, "gid 0 (root)"},
		{"app", func() (UserFiles, error) { return UserFiles{}, errors.New("link") }, ChownFallback{User: 1000}, 0, 0, 0, "link"},
	} {
		uid, gid, warns, err := ResolveChown(c.spec, c.files, c.fb)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q %+v: got %v, want %q", c.spec, c.fb, err, c.err)
			}
			continue
		}
		if err != nil || uid != c.uid || gid != c.gid || len(warns) != c.warns {
			t.Errorf("%q %+v: got %d:%d %v %q, want %d:%d with %d warnings", c.spec, c.fb, uid, gid, err, warns, c.uid, c.gid, c.warns)
		}
	}
}

func TestParseFallbackID(t *testing.T) {
	// On a 32-bit platform int ends at 2147483647, so larger ids are refused there.
	big := strconv.IntSize == 64
	for s, ok := range map[string]bool{"1": true, "1000": true, "2147483647": true, "2147483648": big, "4294967294": big, "0": false, "00": false, "4294967295": false, "4294967296": false, "99999999999999999999": false, "-1": false, "x": false, "": false, "primary": false} {
		if _, err := ParseFallbackID(s); (err == nil) != ok {
			t.Errorf("%q: err %v", s, err)
		}
	}
}
