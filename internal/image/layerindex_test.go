package image

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

const testLayerKey = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestLayerIndexRoundTrip(t *testing.T) {
	ix := &layerIndex{
		ents: map[string]baseState{
			"":                  stDir, // the root entry "./"
			"usr":               stDir,
			"usr/bin/env":       stOther,
			"odd/\xff\xfe name": stOther, // not UTF-8: stored as bytes
			"line\nbreak":       stDir,
		},
		whiteouts: []string{"opt/gone", "a"},
		opaque:    []string{"", "srv/x"},
	}
	b := encodeLayerIndex(ix, testLayerKey)
	if !reflect.DeepEqual(b, encodeLayerIndex(ix, testLayerKey)) {
		t.Error("encoding is not deterministic")
	}
	got, err := decodeLayerIndex(b, testLayerKey)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(ix.whiteouts)
	sort.Strings(ix.opaque)
	if !reflect.DeepEqual(got.ents, ix.ents) || !reflect.DeepEqual(got.whiteouts, ix.whiteouts) || !reflect.DeepEqual(got.opaque, ix.opaque) {
		t.Errorf("round trip changed the listing:\n got %+v\nwant %+v", got, ix)
	}
	other := strings.Replace(testLayerKey, "0", "1", 1)
	if _, err := decodeLayerIndex(b, other); err == nil {
		t.Error("an index written for another layer must be rejected")
	}
	for _, bad := range [][]byte{nil, []byte("x"), b[:len(b)-3], b[:len(b)/2]} {
		if _, err := decodeLayerIndex(bad, testLayerKey); err == nil {
			t.Errorf("damaged index (%d bytes) accepted", len(bad))
		}
	}
}

func TestIndexBuilderLimits(t *testing.T) {
	b := newIndexBuilder()
	b.entry("a", true)
	b.entry("a", false) // the first entry of a path decides
	b.whiteout("w")
	b.opaqueDir("")
	if !b.active() || b.ix.ents["a"] != stDir || len(b.ix.whiteouts) != 1 || len(b.ix.opaque) != 1 {
		t.Fatalf("builder state: %+v", b.ix)
	}
	b.entry("nul\x00name", false) // NUL is the record separator: such a layer is not indexed
	if b.active() || b.ix != nil {
		t.Error("a path with a NUL byte must stop the indexing of the layer")
	}
	b.entry("later", true) // must not panic

	big := newIndexBuilder()
	name := strings.Repeat("x", 1<<20)
	for i := 0; i <= maxLayerIndexBytes>>20; i++ {
		big.entry(name+string(rune('a'+i%26))+strings.Repeat("y", i), false)
	}
	if big.active() {
		t.Error("a listing above the size limit must not be indexed")
	}

	var none *indexBuilder // layers without an index key
	none.entry("a", true)
	none.whiteout("b")
	none.opaqueDir("c")
	if none.active() {
		t.Error("nil builder must be inactive")
	}
}
