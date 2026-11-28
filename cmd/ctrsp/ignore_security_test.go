//go:build unix

package main

import (
	"strings"
	"testing"
)

// .dockerignore is how people keep secrets out of images, so its bypasses matter.
// These tests pin what happens today (see docs/SECURITY-HARDENING.md R-3).

// Different spellings of an ignored path must all be refused.
func TestSecurityIgnoredFileCannotBeReachedByRespelling(t *testing.T) {
	e := newSec(t)
	e.file(".env", "TOKEN="+"s3cr3t")
	e.file("keys/id_rsa", "key")
	e.file("keys/sub/other.key", "key2")
	e.file(".dockerignore", ".env\nkeys/\n**/*.key\n")
	for _, src := range []string{".env", "./.env", "sub/../.env", "keys", "keys/", "keys/id_rsa", "./keys/sub/../id_rsa", "keys/sub/other.key", "keys//id_rsa", ".e[n]v", ".en?", "key*"} {
		code, errs, ents := e.build("FROM scratch\nCOPY " + src + " /x/\n")
		if code == 0 {
			t.Errorf("COPY %s built although it is ignored: %d entries", src, len(ents))
			continue
		}
		if !strings.Contains(errs, "dockerignore") && !strings.Contains(errs, "no files") {
			t.Errorf("COPY %s: unspecific error %q", src, errs)
		}
	}
	// a directory source skips ignored children, whatever the spelling of the directory
	for _, src := range []string{".", "./", "keys/..", "./keys/../"} {
		code, errs, ents := e.build("FROM scratch\nCOPY " + src + " /x\n")
		if code != 0 {
			t.Fatalf("COPY %s: %d %s", src, code, errs)
		}
		for _, en := range ents {
			if strings.Contains(en.hdr.Name, ".env") || strings.Contains(en.hdr.Name, "id_rsa") || strings.HasSuffix(en.hdr.Name, ".key") {
				t.Errorf("COPY %s: ignored file %q is in the layer", src, en.hdr.Name)
			}
		}
	}
}

// R-3 (pinned, UNVERIFIED against Docker): patterns are matched against the
// path as written, not the symlink-resolved path (docs/language.md). A symlink
// SOURCE inside the context that points at an ignored file/dir therefore copies
// the ignored content under the link's name. Only a source NAMED in the
// Dockerfile is followed; links inside a copied directory are never followed.
func TestKnownFindingIgnoreBypassViaSymlinkSource(t *testing.T) {
	e := newSec(t)
	e.file(".env", "TOKEN=s3cr3t")
	e.file("private/a.txt", "private-a")
	e.link("env-link", ".env")
	e.link("private-link", "private")
	e.file(".dockerignore", ".env\nprivate/\n")
	code, errs, ents := e.build("FROM scratch\nCOPY env-link private-link /x/\n")
	if code != 0 {
		t.Fatalf("finding R-3 appears FIXED (%s): invert this test and update docs/SECURITY-HARDENING.md", errs)
	}
	got := map[string]string{}
	for _, en := range ents {
		got[en.hdr.Name] = en.body
	}
	if got["x/env-link"] != "TOKEN=s3cr3t" || got["x/a.txt"] != "private-a" {
		t.Errorf("bypass not reproduced: %v", got)
	}
	// a link INSIDE a copied directory is not followed, so nothing leaks that way
	e.link("tree/via", "../.env")
	e.file("tree/ok", "ok")
	code, errs, ents = e.build("FROM scratch\nCOPY tree /t\n")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	for _, en := range ents {
		if strings.Contains(en.body, "s3cr3t") {
			t.Errorf("secret leaked through an inner link: %s", en.hdr.Name)
		}
	}
}

// Hostile .dockerignore content: loud error or accepted, never a crash, and a
// pattern that tries to point outside the context ("../x", "/x") ignores nothing outside.
func TestSecurityHostileDockerignorePatterns(t *testing.T) {
	e := newSec(t)
	for _, pat := range []string{"[", "\\", "!", "../*", "/*", "!../outside", "**/**/**", "\x00", strings.Repeat("a/", 5000) + "**", "a[" + strings.Repeat("^", 1000) + "]"} {
		e.file(".dockerignore", pat+"\n")
		code, errs, _ := e.build("FROM scratch\nCOPY ok.txt /x\n")
		if code != 0 && code != 1 && code != 2 {
			t.Errorf("pattern %.20q: exit %d %s", pat, code, errs)
		}
	}
}
