package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"containersplice.org/containersplice/internal/image"
)

// d027Dir is the rule of D-027 items 1 and 5 for a directory that COPY CREATES
// above the copied content, as measured by bench/probes/chmod-dir*/ (Docker
// 29.1.3): M & 0777 & ~022, and 0755 when that leaves no owner bit (KD-011).
func d027Dir(m int64) int64 {
	r := m & 0o777 &^ 0o022
	if r&0o700 == 0 {
		return 0o755
	}
	return r
}

// buildDirCopy runs the real CLI path (run -> copySpecs -> AppendFiles) on a
// context holding d/ (mode srcMode) with d/sub/f, and a file; it returns
// name -> mode of the top layer ("a/b/d" without trailing slash).
func buildDirCopy(t testing.TB, srcMode fs.FileMode, chmod string, chown, fileSrc bool) (map[string]int64, int, string) {
	ctx := t.TempDir()
	d := filepath.Join(ctx, "d")
	os.MkdirAll(filepath.Join(d, "sub"), 0o755)
	os.WriteFile(filepath.Join(d, "sub", "f"), []byte("x"), 0o640)
	os.WriteFile(filepath.Join(ctx, "file"), []byte("x"), 0o640)
	os.Chmod(d, srcMode)
	defer os.Chmod(d, 0o755)
	flags := ""
	if chmod != "" {
		flags += " --chmod=" + chmod
	}
	if chown {
		flags += " --chown=1000:1000"
	}
	df := "FROM scratch\nCOPY" + flags + " d /a/b/d\n"
	if fileSrc {
		df = "FROM scratch\nCOPY" + flags + " file /a/b/file\n"
	}
	os.WriteFile(filepath.Join(ctx, "Dockerfile"), []byte(df), 0o644)
	lay := filepath.Join(t.TempDir(), "out")
	var out, errb strings.Builder
	code := run([]string{"build", "-C", ctx, "-f", filepath.Join(ctx, "Dockerfile"), "--layout", lay, "--quiet"}, &out, &errb)
	if code != 0 {
		return nil, code, errb.String()
	}
	return lastLayerT(t, lay), 0, ""
}

func lastLayerT(t testing.TB, lay string) map[string]int64 {
	tt, ok := t.(*testing.T)
	if !ok {
		t.Fatal("need *testing.T")
	}
	return lastLayer(tt, lay)
}

// d027Active reports whether this tree implements the created-directory rule of D-027.
// The invariants of FuzzCreatedDirMode hold either way.
func d027Active(t testing.TB) bool {
	h, code, msg := buildDirCopy(t, 0o755, "0707", false, false)
	if code != 0 {
		t.Fatalf("probe build failed: %s", msg)
	}
	return h["a/b/d"] == 0o705
}

// FuzzCreatedDirMode: for ANY --chmod string and ANY source directory mode, the
// directories ctrsp CREATES above the copied content (a, a/b and the destination
// a/b/d) never carry bits above 0777 (no setuid/setgid/sticky), nothing panics,
// a valid --chmod never fails, a file gets exactly M. With D-027 present,
// created directories must equal the probe rule d027Dir(M).
func FuzzCreatedDirMode(f *testing.F) {
	for _, c := range []string{"", "0644", "0755", "0700", "0000", "0777", "1777", "4755", "2755", "0640", "0222", "0707", "0020", "0002", "0660", "0770", "0666", "7777", "0070", "0007", "u+x", "08", "10000"} {
		f.Add(c, uint16(0o755), false, false)
		f.Add(c, uint16(0o700), true, false)
		f.Add(c, uint16(0o750), false, true)
	}
	active := -1
	f.Fuzz(func(t *testing.T, chmod string, srcMode uint16, chown, fileSrc bool) {
		if len(chmod) > 12 || strings.ContainsAny(chmod, " \t\r\n\\\"'$`#=") || strings.IndexFunc(chmod, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
			t.Skip()
		}
		sm := fs.FileMode(srcMode)&0o777 | 0o700
		h, code, msg := buildDirCopy(t, sm, chmod, chown, fileSrc)
		m, perr := image.ParseChmod(chmod)
		if code != 0 {
			if perr == nil && chmod != "" {
				t.Fatalf("valid --chmod=%s failed: %s", chmod, msg)
			}
			if code == 2 || code < 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			return
		}
		if perr != nil && chmod != "" {
			t.Fatalf("invalid --chmod=%s accepted", chmod)
		}
		created := []string{"a", "a/b"}
		leaf := "a/b/file"
		if !fileSrc {
			created = append(created, "a/b/d")
			leaf = "a/b/d/sub/f"
		}
		for _, n := range created {
			mode, ok := h[n]
			if !ok {
				continue // over scratch the engine emits them; absence is checked by the unit tests
			}
			if mode&^0o777 != 0 {
				t.Fatalf("created dir %q has mode %o with bits above 0777 (chmod %q, src %o)", n, mode, chmod, sm)
			}
		}
		if chmod == "" {
			return
		}
		want := int64(m.Perm())
		for bit, o := range map[fs.FileMode]int64{fs.ModeSetuid: 0o4000, fs.ModeSetgid: 0o2000, fs.ModeSticky: 0o1000} {
			if m&bit != 0 {
				want |= o
			}
		}
		if got := h[leaf]; got != want {
			t.Fatalf("%s: mode %o, want exactly %o (chmod %q)", leaf, got, want, chmod)
		}
		if active < 0 {
			active = 0
			if d027Active(t) {
				active = 1
			}
		}
		if active == 1 {
			for _, n := range created {
				if got := h[n]; got != d027Dir(want) {
					t.Fatalf("D-027: created dir %q has %04o, probe rule says %04o (chmod %q)", n, got, d027Dir(want), chmod)
				}
			}
		}
	})
}

// TestCreatedDirModeProbeTable replays the measured values of D-027 and
// the probe notes under bench/probes/chmod-dir*/; skipped on trees without D-027.
func TestCreatedDirModeProbeTable(t *testing.T) {
	if !d027Active(t) {
		t.Skip("D-027 (created-directory rule) is not in this tree")
	}
	table := map[string]int64{
		"1777": 0o755, "4755": 0o755, "2755": 0o755, "0777": 0o755, "0666": 0o644,
		"0644": 0o644, "0755": 0o755, "0700": 0o700, "0640": 0o640, "0000": 0o755, // 0000: KD-011 floor
		"0222": 0o200, "0707": 0o705, "0020": 0o755, "0002": 0o755, "0660": 0o640, "0770": 0o750,
	}
	for chmod, want := range table {
		h, code, msg := buildDirCopy(t, 0o755, chmod, false, false)
		if code != 0 {
			t.Fatalf("--chmod=%s: %s", chmod, msg)
		}
		for _, n := range []string{"a", "a/b", "a/b/d"} {
			if got := h[n]; got != want {
				t.Errorf("--chmod=%s: %s is %04o, probe table says %04o", chmod, n, got, want)
			}
		}
	}
}
