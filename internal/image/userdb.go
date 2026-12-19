package image

import (
	"archive/tar"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// User and group names for COPY/ADD --chown (D-134).
//
// Docker resolves a --chown name by reading /etc/passwd and /etc/group of the
// image being built (base plus the layers of earlier steps). That is a file
// read, so ctrsp does the same: ReadUserFiles reads the two files from the
// merged layers, top layer first, and stops as soon as both are decided.

// maxUserFileBytes bounds what is read of /etc/passwd or /etc/group.
const maxUserFileBytes = 16 << 20

// UserFiles holds /etc/passwd and /etc/group of an image. A nil slice means
// the file does not exist in the image.
type UserFiles struct {
	Passwd, Group []byte
}

var userFileNames = [2]string{"etc/passwd", "etc/group"}

// ReadUserFiles returns /etc/passwd and /etc/group as the merged layers of img
// have them. A layer whose index (D-052) shows that it holds neither file is
// not read. A file that is not a regular file (a symlink, a hard link, or a
// symlinked /etc) is an error: ctrsp does not follow links here.
func ReadUserFiles(img v1.Image) (UserFiles, error) {
	var out UserFiles
	layers, err := img.Layers()
	if err != nil {
		return out, err
	}
	open := map[string]bool{userFileNames[0]: true, userFileNames[1]: true}
	content := map[string][]byte{}
	for i := len(layers) - 1; i >= 0 && len(open) > 0; i-- {
		var opaque, whiteouts []string
		if ix := lookupIndexFor(layerIndexKey(layers[i])); ix != nil && !indexTouchesUserFiles(ix, open) {
			hideUserFiles(open, ix.opaque, ix.whiteouts) // the layer holds neither file: not read
			continue
		}
		if opaque, whiteouts, err = readUserFilesLayer(layers[i], open, content); err != nil {
			return out, err
		}
		hideUserFiles(open, opaque, whiteouts)
	}
	out.Passwd, out.Group = content[userFileNames[0]], content[userFileNames[1]]
	return out, nil
}

// indexTouchesUserFiles reports whether a layer, by its index, holds one of
// the open files or a non-directory /etc; only then must it be read.
func indexTouchesUserFiles(ix *layerIndex, open map[string]bool) bool {
	if st, ok := ix.ents["etc"]; ok && st != stDir {
		return true
	}
	for p := range open {
		if _, ok := ix.ents[p]; ok {
			return true
		}
	}
	return false
}

// hideUserFiles applies the whiteouts and opaque directories of one layer:
// they hide the files in LOWER layers only, so they are applied after the
// whole layer was read.
func hideUserFiles(open map[string]bool, opaque, whiteouts []string) {
	for p := range open {
		for _, t := range whiteouts {
			if p == t || strings.HasPrefix(p, t+"/") {
				delete(open, p)
			}
		}
		for _, o := range opaque {
			if o == "" || strings.HasPrefix(p, o+"/") {
				delete(open, p)
			}
		}
	}
}

func readUserFilesLayer(l v1.Layer, open map[string]bool, content map[string][]byte) (opaque, whiteouts []string, err error) {
	rc, err := openLayer(l)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	found := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		n, err := cleanLayerName(h.Name)
		if err != nil {
			return nil, nil, err
		}
		dir, base := path.Dir(n), path.Base(n)
		if dir == "." {
			dir = ""
		}
		switch {
		case base == ".wh..wh..opq":
			opaque = append(opaque, dir)
		case strings.HasPrefix(base, ".wh."):
			whiteouts = append(whiteouts, path.Join(dir, base[4:]))
		case n == "etc" && h.Typeflag != tar.TypeDir:
			if open[userFileNames[0]] || open[userFileNames[1]] {
				return nil, nil, fmt.Errorf("/etc is not a directory in the image being built (tar type %q); ctrsp does not follow links to read /etc/passwd", h.Typeflag)
			}
		case open[n] && !found[n]: // the first entry of a layer wins, as in the D-052 index (scanLayers)
			if h.Typeflag != tar.TypeReg {
				return nil, nil, fmt.Errorf("/%s is not a regular file in the image being built (tar type %q); ctrsp does not follow links", n, h.Typeflag)
			}
			if h.Size > maxUserFileBytes {
				return nil, nil, fmt.Errorf("/%s is %d bytes, more than %d", n, h.Size, maxUserFileBytes)
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, nil, err
			}
			content[n] = b
			found[n] = true
		}
	}
	for n := range found {
		delete(open, n)
	}
	return opaque, whiteouts, nil
}

// ChownFallback says what an unknown name becomes (D-134). Zero values
// mean "no fallback": an unknown name is an error. Ids are never 0.
type ChownFallback struct {
	User         int  // --unknown-user: uid for a user that is not found
	Group        int  // --unknown-group=<gid>
	GroupPrimary bool // --unknown-group=primary: the user's primary group (Docker's behaviour)
}

// ResolveChown turns a --chown value into numeric uid and gid, as BuildKit
// does (measured with buildx 0.30.1 / BuildKit 0.26 and 0.35, D-134):
//
//   - "user" or "user:"  : a number is the uid and the gid is the same number;
//     a name is looked up in /etc/passwd and gives uid and primary gid.
//   - "user:group"       : the group part is a number or a name from /etc/group.
//   - ":group"           : uid 0.
//   - a part that parses as a number is a number, even if a name like it exists.
//   - the first matching line wins.
//
// Docker silently uses 0 (or the user's primary group) when a name is not
// found, or when the file is missing; ctrsp refuses instead, because a typo
// would otherwise make files owned by root without any message. fb opts in to
// a fixed fallback; every use of it is returned as a warning.
//
// files is called only when a name has to be looked up. Its errors (links,
// --no-inspect-base) are never covered by the fallback.
func ResolveChown(spec string, files func() (UserFiles, error), fb ChownFallback) (uid, gid int, warns []string, err error) {
	u, g, hasColon := strings.Cut(spec, ":")
	if strings.Contains(g, ":") {
		return 0, 0, nil, fmt.Errorf("--chown=%q: expected user[:group]", spec)
	}
	var uf *UserFiles
	load := func() (*UserFiles, error) {
		if uf == nil {
			f, err := files()
			if err != nil {
				return nil, err
			}
			uf = &f
		}
		return uf, nil
	}
	primary := -1
	switch n, ok := chownNumber(u); {
	case u == "":
		uid = 0
	case ok:
		uid = n
	case n < 0 && IsDigits(u):
		return 0, 0, nil, fmt.Errorf("--chown=%q: uid %s is out of range", spec, u)
	default:
		f, err := load()
		if err != nil {
			return 0, 0, nil, err
		}
		var why string
		if f.Passwd == nil {
			why = "the image being built has no /etc/passwd"
		} else {
			id, pg, found, err := lookupPasswd(f.Passwd, u)
			if err != nil {
				return 0, 0, nil, fmt.Errorf("--chown=%q: /etc/passwd: %w", spec, err)
			}
			if found {
				uid, primary = id, pg
			} else {
				why = "it is not in /etc/passwd of the image being built"
			}
		}
		if why != "" {
			if fb.User == 0 {
				return 0, 0, nil, fmt.Errorf("--chown=%q: user %q not found: %s (Docker would silently use uid 0; ctrsp refuses; use a numeric uid or --unknown-user=<uid>)", spec, u, why)
			}
			uid = fb.User
			warns = append(warns, fmt.Sprintf("--chown=%q: user %q not found (%s): using uid %d (--unknown-user)", spec, u, why, uid))
		}
	}
	switch n, ok := chownNumber(g); {
	case g == "" && primary >= 0:
		gid = primary
	case g == "" && u == "" && hasColon:
		gid = 0
	case g == "":
		gid = uid
	case ok:
		gid = n
	case n < 0 && IsDigits(g):
		return 0, 0, nil, fmt.Errorf("--chown=%q: gid %s is out of range", spec, g)
	default:
		f, err := load()
		if err != nil {
			return 0, 0, nil, err
		}
		var why string
		if f.Group == nil {
			why = "the image being built has no /etc/group"
		} else {
			id, found, err := lookupGroup(f.Group, g)
			if err != nil {
				return 0, 0, nil, fmt.Errorf("--chown=%q: /etc/group: %w", spec, err)
			}
			if found {
				gid = id
			} else {
				why = "it is not in /etc/group of the image being built"
			}
		}
		if why != "" {
			switch {
			case fb.GroupPrimary && (primary == 0 || (primary < 0 && uid == 0)):
				return 0, 0, nil, fmt.Errorf("--chown=%q: group %q not found: %s; --unknown-group=primary would give gid 0 (root), which no fallback may do; use a numeric gid", spec, g, why)
			case fb.GroupPrimary && primary >= 0:
				gid = primary
				warns = append(warns, fmt.Sprintf("--chown=%q: group %q not found (%s): using the user's primary group %d (--unknown-group=primary)", spec, g, why, gid))
			case fb.GroupPrimary:
				gid = uid // a numeric or fallback user has no primary group: as Docker, the gid is the uid
				warns = append(warns, fmt.Sprintf("--chown=%q: group %q not found (%s): using gid %d, the uid, because the user has no entry in /etc/passwd (--unknown-group=primary)", spec, g, why, gid))
			case fb.Group != 0:
				gid = fb.Group
				warns = append(warns, fmt.Sprintf("--chown=%q: group %q not found (%s): using gid %d (--unknown-group)", spec, g, why, gid))
			default:
				return 0, 0, nil, fmt.Errorf("--chown=%q: group %q not found: %s (Docker would silently use the user's primary group; ctrsp refuses; use a numeric gid or --unknown-group=<gid>|primary)", spec, g, why)
			}
		}
	}
	return uid, gid, warns, nil
}

// ParseFallbackID parses an --unknown-user/--unknown-group id: 1 to
// 4294967294. 0 (root) is refused so that no fallback can make files owned by
// root; 4294967295 means "no id" to Linux.
func ParseFallbackID(s string) (int, error) {
	n, ok := chownNumber(s)
	if !ok || n == 0 || uint64(n) == math.MaxUint32 {
		return 0, fmt.Errorf("%q: expected a number from 1 to 4294967294 (0, root, is not allowed)", s)
	}
	return n, nil
}

// chownNumber parses a non-negative 32-bit id. n is -1 for digits out of range.
// strconv.Atoi checks the range of int itself, so on a 32-bit platform ids
// above 2147483647 are out of range instead of wrapping to negative numbers.
func chownNumber(s string) (n int, ok bool) {
	if !IsDigits(s) {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil || uint64(v) > math.MaxUint32 {
		return -1, false
	}
	return v, true
}

// IsDigits reports whether s is a non-empty string of ASCII digits.
func IsDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// lookupPasswd finds name in passwd (name:pass:uid:gid:...); the first match wins.
func lookupPasswd(b []byte, name string) (uid, gid int, ok bool, err error) {
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) < 4 || f[0] != name {
			continue
		}
		u, ok1 := chownNumber(f[2])
		g, ok2 := chownNumber(f[3])
		if !ok1 || !ok2 {
			return 0, 0, false, fmt.Errorf("line for %q has no valid uid/gid: %q", name, strings.TrimSpace(line))
		}
		return u, g, true, nil
	}
	return 0, 0, false, nil
}

// lookupGroup finds name in group (name:pass:gid:members); the first match wins.
func lookupGroup(b []byte, name string) (gid int, ok bool, err error) {
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) < 3 || f[0] != name {
			continue
		}
		g, ok := chownNumber(f[2])
		if !ok {
			return 0, false, fmt.Errorf("line for %q has no valid gid: %q", name, strings.TrimSpace(line))
		}
		return g, true, nil
	}
	return 0, false, nil
}
