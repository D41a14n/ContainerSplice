package image

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"
)

// FuzzParseChmod: ParseChmod never panics; it accepts exactly the strings made
// only of octal digits whose value is <= 07777 (leading zeros allowed), and the
// accepted mode converts back (tarMode) to that same number.
func FuzzParseChmod(f *testing.F) {
	for _, s := range []string{"", "0", "000", "0755", "7777", "10000", "0o755", "u+x", "-1", "+1", "08", "0x1ff", "755 ", " 755",
		"0000000000000000000000755", "٠٧٥٥", "7777777777777777777777777777777777", "1_0", "\x00", "755\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := ParseChmod(s)
		n, perr := strconv.ParseUint(s, 8, 64)
		octal := s != "" && strings.Trim(s, "01234567") == "" && perr == nil
		if err != nil {
			if m != 0 {
				t.Fatalf("error with non-zero mode %v", m)
			}
			if octal && n <= 0o7777 {
				t.Fatalf("%q is a valid mode (%o) but was refused: %v", s, n, err)
			}
			return
		}
		if !octal || n > 0o7777 {
			t.Fatalf("%q accepted as %v", s, m)
		}
		if m&^(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			t.Fatalf("%q: mode %v has foreign type bits", s, m)
		}
		if got := tarMode(m); got != int64(n) {
			t.Fatalf("%q: tarMode(ParseChmod) = %o, want %o", s, got, n)
		}
	})
}
