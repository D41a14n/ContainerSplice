package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"containersplice.org/containersplice/internal/image"
)

// Tests for the Docker-compatible build flags: -t, --target, --iidfile,
// --metadata-file, --label, -o.

func TestTagAnnotatesLayout(t *testing.T) {
	code, _, errs, lay := buildIn(t, "FROM scratch\nCOPY a.txt /a\n", "-t", "example.com/app:1", "--tag", "example.com/app:latest")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	p, err := layout.FromPath(lay)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	im, _ := idx.IndexManifest()
	var names []string
	for _, d := range im.Manifests {
		names = append(names, d.Annotations[image.RefNameAnnotation])
	}
	if got := strings.Join(names, ","); got != "example.com/app:1,example.com/app:latest" {
		t.Errorf("ref names %q", got)
	}
}

func TestTagInvalid(t *testing.T) {
	code, _, errs, _ := buildIn(t, "FROM scratch\n", "-t", "Bad Ref")
	if code != 2 || !strings.Contains(errs, `-t "Bad Ref"`) {
		t.Errorf("exit %d: %s", code, errs)
	}
}

// layoutImage returns the first image of the OCI layout at dir.
func layoutImage(t *testing.T, dir string) v1.Image {
	t.Helper()
	p, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	img, err := idx.Image(im.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestTarget(t *testing.T) {
	df := "FROM scratch AS one\nCOPY a.txt /a\nFROM scratch AS two\nLABEL x=y\n"
	code, _, errs, lay := buildIn(t, df, "--target", "ONE")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	img := layoutImage(t, lay)
	ls, _ := img.Layers()
	cf, _ := img.ConfigFile()
	if len(ls) != 1 || cf.Config.Labels["x"] != "" {
		t.Errorf("built the wrong stage: %d layers, labels %v", len(ls), cf.Config.Labels)
	}
	code, _, errs, _ = buildIn(t, df, "--target", "three")
	if code != 2 || !strings.Contains(errs, `stage "three" not found`) {
		t.Errorf("unknown target: exit %d: %s", code, errs)
	}
}

func TestIIDAndMetadataFiles(t *testing.T) {
	dir := t.TempDir()
	iid, meta := filepath.Join(dir, "iid"), filepath.Join(dir, "meta.json")
	code, out, errs, lay := buildIn(t, "FROM scratch\nCOPY a.txt /a\n", "--iidfile", iid, "--metadata-file", meta, "-t", "example.com/app:1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	b, err := os.ReadFile(iid)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != out {
		t.Errorf("iidfile %q, stdout %q", b, out)
	}
	var m map[string]string
	if b, err = os.ReadFile(meta); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	cfg, _ := layoutImage(t, lay).ConfigName()
	if m["containerimage.digest"] != out || m["containerimage.config.digest"] != cfg.String() || m["image.name"] != "example.com/app:1" {
		t.Errorf("metadata %v", m)
	}
}

func TestLabelFlag(t *testing.T) {
	code, _, errs, lay := buildIn(t, "FROM scratch\nLABEL a=file b=keep\n", "--label", "a=cli", "--label", "c")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	cf, _ := layoutImage(t, lay).ConfigFile()
	l := cf.Config.Labels
	if l["a"] != "cli" || l["b"] != "keep" {
		t.Errorf("labels %v", l)
	}
	if v, ok := l["c"]; !ok || v != "" {
		t.Errorf("label c: %q %v", v, ok)
	}
}

func TestOutputTar(t *testing.T) {
	ctx := t.TempDir()
	mustWrite(t, filepath.Join(ctx, "a.txt"), "hello\n")
	mustWrite(t, filepath.Join(ctx, "Dockerfile"), "FROM scratch\nCOPY a.txt /a\n")
	tarPath := filepath.Join(t.TempDir(), "img.tar")
	meta := filepath.Join(t.TempDir(), "meta.json")
	var out, errb bytes.Buffer
	code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "-o", "type=docker,dest=" + tarPath, "-t", "example.com/app:1", "--metadata-file", meta}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	tag, _ := name.NewTag("example.com/app:1")
	img, err := tarball.ImageFromPath(tarPath, &tag)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := img.ConfigName()
	var m map[string]string
	b, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["containerimage.config.digest"] != cfg.String() {
		t.Errorf("tar config %s, metadata %v", cfg, m)
	}
}

func TestOutputFlagErrors(t *testing.T) {
	for spec, want := range map[string]string{
		"type=image,dest=x": "unsupported type",
		"type=tar":          "dest= is required",
		"dest=x,foo=1":      "unsupported key",
		"x.tar":             "KEY=VALUE",
		"dest=x":            "type= is required",
		"type=tar,dest=-":   "not supported",
	} {
		var out, errb bytes.Buffer
		code := run([]string{"build", "-f", td("basic.Dockerfile"), "-o", spec}, &out, &errb)
		if code != 2 || !strings.Contains(errb.String(), want) {
			t.Errorf("%s: exit %d: %s", spec, code, errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"build", "-f", td("basic.Dockerfile"), "-o", "type=tar,dest=a", "-o", "type=tar,dest=b"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "-o given 2 times") {
		t.Errorf("-o twice: exit %d: %s", code, errb.String())
	}
	// -o with --layout: two outputs
	code, _, errs, _ := buildIn(t, "FROM scratch\n", "-o", "type=tar,dest=x.tar")
	if code != 2 || !strings.Contains(errs, "exactly one") {
		t.Errorf("two outputs: exit %d: %s", code, errs)
	}
}

func TestOutputOCI(t *testing.T) {
	ctx := t.TempDir()
	mustWrite(t, filepath.Join(ctx, "Dockerfile"), "FROM scratch\nLABEL a=b\n")
	dir := filepath.Join(t.TempDir(), "lay")
	var out, errb bytes.Buffer
	if code := run([]string{"build", "-f", filepath.Join(ctx, "Dockerfile"), "--output", "type=oci,dest=" + dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	d, _ := layoutImage(t, dir).Digest()
	if d.String() != strings.TrimSpace(out.String()) {
		t.Errorf("layout %s, stdout %s", d, out.String())
	}
}

func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
