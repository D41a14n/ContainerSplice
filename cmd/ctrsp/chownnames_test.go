package main

import (
	"fmt"
	"strings"
	"testing"

	"containersplice.org/containersplice/internal/image"
)

// D-134: --chown names are looked up in /etc/passwd and /etc/group of the
// image being built, including files added by earlier steps of the build.
// Expected owners are those docker buildx 0.30.1 gave (probe of 2026-12-12).
func TestChownNames(t *testing.T) {
	files := map[string][]byte{
		"passwd": []byte("root:x:0:0::/root:/bin/sh\napp:x:1500:1600::/home/app:/bin/sh\n"),
		"group":  []byte("root:x:0:\ngrp2:x:2600:\n"),
		"f":      []byte("hi"),
		"a.tar":  mkTar(t, ae{name: "t", body: "z"}),
	}
	const etc = "FROM scratch AS b\nCOPY passwd group /etc/\n"
	for _, c := range []struct {
		df, file, owner string
	}{
		{etc + "COPY --chown=app f /x\n", "x", "1500:1600"},
		{etc + "COPY --chown=app:grp2 f /x\n", "x", "1500:2600"},
		{etc + "COPY --chown=app:7 f /x\n", "x", "1500:7"},
		{etc + "COPY --chown=7:grp2 f /x\n", "x", "7:2600"},
		{etc + "ADD --chown=app:grp2 f /x\n", "x", "1500:2600"},
		{etc + "ADD --chown=app a.tar /d/\n", "d/t", "1500:1600"},
		{etc + "COPY --chown=app <<EOF /x\nhi\nEOF\n", "x", "1500:1600"},
		// a later stage built FROM the earlier one sees its files
		{etc + "FROM b\nCOPY --chown=app f /x\n", "x", "1500:1600"},
		// COPY --from: the names come from the stage being built, not the source stage
		{"FROM scratch AS s\nCOPY f /x\n" + etc + "COPY --from=s --chown=app:grp2 /x /y\n", "y", "1500:2600"},
	} {
		code, _, errs, lay := addBuild(t, c.df, files)
		if code != 0 {
			t.Errorf("%q: exit %d: %s", c.df, code, errs)
			continue
		}
		ents := addLayer(t, lay, layerCount(t, lay)-1)
		got := ""
		for _, e := range ents {
			if strings.TrimSuffix(e.hdr.Name, "/") == c.file {
				got = fmt.Sprintf("%d:%d", e.hdr.Uid, e.hdr.Gid)
			}
		}
		if got != c.owner {
			t.Errorf("%q: %s owned by %q, want %s", c.df, c.file, got, c.owner)
		}
	}
}

func TestChownNamesFailLoudly(t *testing.T) {
	files := map[string][]byte{
		"passwd": []byte("app:x:1500:1600::/:/bin/sh\n"),
		"group":  []byte("grp2:x:2600:\n"),
		"f":      []byte("hi"),
	}
	const etc = "FROM scratch AS b\nCOPY passwd group /etc/\n"
	for df, want := range map[string]string{
		etc + "COPY --chown=nobody f /x\n":      `user "nobody" not found`,
		etc + "COPY --chown=app:app f /x\n":     `group "app" not found`,
		"FROM scratch\nCOPY --chown=app f /x\n": "no /etc/passwd",
		// the source stage has the files, the stage being built does not
		etc + "FROM scratch\nCOPY f /y\nCOPY --from=0 --chown=app /etc/passwd /p\n": "no /etc/passwd",
	} {
		code, _, errs, _ := addBuild(t, df, files)
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d, stderr %q (want %q)", df, code, errs, want)
		}
	}
}

// --no-inspect-base does not read base layers, so a name over a base with
// layers is refused rather than guessed; over scratch the files come from this
// build and are read.
func TestChownNamesNoInspectBase(t *testing.T) {
	files := map[string][]byte{"passwd": []byte("app:x:1500:1600::/:/bin/sh\n"), "f": []byte("hi")}
	code, _, errs, _ := addBuild(t, "FROM scratch\nCOPY passwd /etc/\nCOPY --chown=app f /x\n", files, "--no-inspect-base")
	if code != 0 {
		t.Fatalf("scratch: exit %d: %s", code, errs)
	}
	code, _, errs, _ = addBuild(t, "FROM scratch AS b\nCOPY passwd /etc/\nFROM b\nCOPY --chown=app f /x\n", files, "--no-inspect-base")
	if code == 0 || !strings.Contains(errs, "--no-inspect-base does not read") {
		t.Fatalf("base with layers: exit %d, stderr %q", code, errs)
	}
	// numeric ids never read anything
	code, _, errs, _ = addBuild(t, "FROM scratch AS b\nCOPY passwd /etc/\nFROM b\nCOPY --chown=1:2 f /x\n", files, "--no-inspect-base")
	if code != 0 {
		t.Fatalf("numeric: exit %d: %s", code, errs)
	}
}

func layerCount(t *testing.T, lay string) int {
	t.Helper()
	img, err := image.Open(lay, image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	return len(ls)
}

// --unknown-user / --unknown-group (D-134): opt-in fallback with a warning
// that --quiet does not hide; refused with --strict and for id 0.
func TestChownUnknownFlags(t *testing.T) {
	files := map[string][]byte{"passwd": []byte("app:x:1500:1600::/:/bin/sh\n"), "group": []byte("grp2:x:2600:\n"), "f": []byte("hi")}
	const etc = "FROM scratch\nCOPY passwd group /etc/\n"
	code, _, errs, lay := addBuild(t, etc+"COPY --chown=nobody:nogrp f /x\n", files, "--unknown-user=1000", "--unknown-group=primary", "--quiet")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if strings.Count(errs, "warning:") != 2 || !strings.Contains(errs, "line 3") || !strings.Contains(errs, `user "nobody" not found`) {
		t.Errorf("warnings: %q", errs)
	}
	for _, e := range addLayer(t, lay, layerCount(t, lay)-1) {
		if e.hdr.Name == "x" && (e.hdr.Uid != 1000 || e.hdr.Gid != 1000) {
			t.Errorf("owner %d:%d", e.hdr.Uid, e.hdr.Gid)
		}
	}
	code, _, errs, _ = addBuild(t, etc+"COPY --chown=app:nogrp f /x\n", files, "--unknown-group=77")
	if code != 0 || !strings.Contains(errs, "using gid 77") {
		t.Errorf("group: exit %d %q", code, errs)
	}
	// nothing unknown: no warning
	code, _, errs, _ = addBuild(t, etc+"COPY --chown=app f /x\n", files, "--unknown-user=1000")
	if code != 0 || strings.Contains(errs, "warning") {
		t.Errorf("known: exit %d %q", code, errs)
	}
	for _, args := range [][]string{
		{"--unknown-user=0"}, {"--unknown-group=0"}, {"--unknown-user=4294967295"}, {"--unknown-user=root"},
		{"--unknown-group=prim"}, {"--unknown-user=1000", "--strict"}, {"--unknown-group=primary", "--strict"},
	} {
		code, _, errs, _ := addBuild(t, etc+"COPY --chown=nobody f /x\n", files, args...)
		if code != exitUsage {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
	// --no-inspect-base over a base with layers stays an error with the flags
	code, _, errs, _ = addBuild(t, "FROM scratch AS b\nCOPY passwd /etc/\nFROM b\nCOPY --chown=nobody f /x\n", files, "--no-inspect-base", "--unknown-user=1000")
	if code == 0 || !strings.Contains(errs, "--no-inspect-base does not read") {
		t.Errorf("no-inspect-base: exit %d %q", code, errs)
	}
}
