package gzip

// Layer digests must not change when the Go toolchain changes (D-139). These
// tests pin the compressed output of this frozen copy of Go 1.27.5's
// compress/gzip and compress/flate: a change here changes the digest of every
// image layer ctrsp writes and must be a deliberate, recorded decision.

import (
	"bytes"
	stdgzip "compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"math/rand"
	"runtime"
	"strings"
	"testing"
)

// frozenInputs is deterministic data of different kinds: text, a repeated
// pattern, pseudo-random bytes and a mix, large enough to cross block borders.
func frozenInputs() map[string][]byte {
	r := rand.New(rand.NewSource(1))
	random := make([]byte, 300<<10)
	r.Read(random)
	var text strings.Builder
	for i := 0; text.Len() < 400<<10; i++ {
		text.WriteString("line ")
		text.WriteString(strings.Repeat(string(rune('a'+i%26)), 1+i%17))
		text.WriteString(" ContainerSplice builds images from files.\n")
	}
	mixed := append(append([]byte{}, random[:64<<10]...), text.String()[:200<<10]...)
	return map[string][]byte{
		"empty":   {},
		"text":    []byte(text.String()),
		"pattern": bytes.Repeat([]byte{0, 1, 2, 3, 255}, 100000),
		"random":  random,
		"mixed":   mixed,
	}
}

func compress(t *testing.T, b []byte, level int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewWriterLevel(&buf, level)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// want is the sha256 of the compressed output, by input and level.
var want = map[string]map[int]string{
	"empty": {
		BestSpeed:          "458c5a203299dd326aa747fee1bbc7709bfbd560507d1603459d9f7d9eb6be76",
		DefaultCompression: "ac73670af3abed54ac6fb4695131f4099be9fbe39d6076c5d0264a6bbdae9d83",
	},
	"text": {
		BestSpeed:          "042808dcc1d382127d1c5fb5475f5aa4f4cb70b26c36c3d920c869d85ed99f20",
		DefaultCompression: "0c7b32a8548521ebb4d2361ad49d89e93197636500640349b9f8988ad1dc599a",
	},
	"pattern": {
		BestSpeed:          "48d7120bc4728b52c4031d99722aaa05e2ce9f988358bd5a24d128bb2ceade86",
		DefaultCompression: "490a94b95409bcc3efccf7cd25c07717d6324d4b898a833a0b9fe37de20e9bc4",
	},
	"random": {
		BestSpeed:          "9a0769afdc281c432ba9dc2e4fe97a4a6652a15d9b385478692a384d549858a3",
		DefaultCompression: "303e72b383fc280d4b2c10be5b554148d25a8769ed67a416ad634ba8fafd1b8c",
	},
	"mixed": {
		BestSpeed:          "b361ea1ba80bc5a886810e762d6949c873e9286cdbf8aa66610e85f00a24be5f",
		DefaultCompression: "7e280812ee5fd94197ee0f4865683c14fd9a5480ef640613095a2a51b50a3c20",
	},
}

func TestFrozenOutput(t *testing.T) {
	for name, in := range frozenInputs() {
		for _, level := range []int{BestSpeed, DefaultCompression} {
			out := compress(t, in, level)
			sum := sha256.Sum256(out)
			got := hex.EncodeToString(sum[:])
			if w := want[name][level]; got != w {
				t.Errorf("%s level %d: compressed sha256 %s, want %s", name, level, got, w)
			}
			// The output must still be valid gzip that decompresses to the input.
			zr, err := stdgzip.NewReader(bytes.NewReader(out))
			if err != nil {
				t.Fatal(err)
			}
			var back bytes.Buffer
			if _, err := back.ReadFrom(zr); err != nil || !bytes.Equal(back.Bytes(), in) {
				t.Errorf("%s level %d: round trip failed: %v", name, level, err)
			}
		}
	}
}

// TestSameAsGo1275 checks that the copy is byte-identical to the standard
// library it was taken from. It only runs with that toolchain.
func TestSameAsGo1275(t *testing.T) {
	if runtime.Version() != "go1.27.5" {
		t.Skipf("toolchain %s: only compared with go1.27.5", runtime.Version())
	}
	for name, in := range frozenInputs() {
		for _, level := range []int{BestSpeed, DefaultCompression} {
			var buf bytes.Buffer
			w, _ := stdgzip.NewWriterLevel(&buf, level)
			w.Write(in)
			w.Close()
			if !bytes.Equal(buf.Bytes(), compress(t, in, level)) {
				t.Errorf("%s level %d: differs from go1.27.5 compress/gzip", name, level)
			}
		}
	}
}
