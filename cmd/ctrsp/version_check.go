package main

// ctrsp version --check (D-140): asks the download host for the newest
// released version, only when the user runs this command. Nothing else in
// ctrsp does this; builds never do.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// latestURL is the one file the check reads. Tests replace it.
var latestURL = "https://get.beta.containersplice.org/ctrsp/latest"

const installPage = "https://beta.containersplice.org/install.html"

var releaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

// fetchLatest reads the newest released version. The request carries no
// install ID, no version and nothing about the build: a plain GET with the
// user agent "ctrsp". Redirects are refused, so the answer can only come from
// the download host itself.
func fetchLatest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ctrsp")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return fmt.Errorf("redirect refused")
	}}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", latestURL, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 129))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if len(b) > 128 || !releaseVersion.MatchString(v) {
		return "", fmt.Errorf("%s did not return a version", latestURL)
	}
	return v, nil
}

// compareVersions orders two release versions as semantic versioning does
// (pre-release identifiers compared field by field, numbers numerically, a
// release above its pre-releases). Both must match releaseVersion.
func compareVersions(a, b string) int {
	split := func(v string) (core [3]int, pre []string) {
		v = strings.TrimPrefix(v, "v")
		if i := strings.IndexByte(v, '-'); i >= 0 {
			pre = strings.Split(v[i+1:], ".")
			v = v[:i]
		}
		for i, f := range strings.SplitN(v, ".", 3) {
			core[i], _ = strconv.Atoi(f)
		}
		return core, pre
	}
	ca, pa := split(a)
	cb, pb := split(b)
	for i := range ca {
		if ca[i] != cb[i] {
			return cmpInt(ca[i], cb[i])
		}
	}
	switch {
	case len(pa) == 0 && len(pb) == 0:
		return 0
	case len(pa) == 0:
		return 1
	case len(pb) == 0:
		return -1
	}
	for i := 0; i < len(pa) && i < len(pb); i++ {
		na, ea := strconv.Atoi(pa[i])
		nb, eb := strconv.Atoi(pb[i])
		switch {
		case ea == nil && eb == nil:
			if na != nb {
				return cmpInt(na, nb)
			}
		case ea == nil: // numeric identifiers sort below alphanumeric ones
			return -1
		case eb == nil:
			return 1
		default:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(pa), len(pb))
}

// currentVersion is this binary's release version: the one set by the release
// build, else the module version (go install ...@v0.1.0-beta.9), else "".
func currentVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "(devel)" && !pseudoVersion.MatchString(bi.Main.Version) {
		return bi.Main.Version
	}
	return ""
}

// pseudoVersion matches Go's versions for untagged commits
// (v0.0.0-20261227143311-1b2329b7923b, also with +dirty): development builds.
var pseudoVersion = regexp.MustCompile(`[-.]\d{14}-[0-9a-f]{12}(\+.*)?$`)

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// versionCheckText is the line printed after the version text.
func versionCheckText(current, latest string) string {
	if !releaseVersion.MatchString(current) {
		return fmt.Sprintf("latest release: %s (this is a development build)\n", latest)
	}
	switch c := compareVersions(current, latest); {
	case c < 0:
		return fmt.Sprintf("latest release: %s (newer than this version; to update see %s)\n", latest, installPage)
	case c > 0:
		return fmt.Sprintf("latest release: %s (this version is newer)\n", latest)
	}
	return fmt.Sprintf("latest release: %s (this version is up to date)\n", latest)
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	check := false
	for _, a := range args {
		switch a {
		case "--check":
			check = true
		case "-h", "--help":
			fmt.Fprint(stdout, versionUsage)
			return exitOK
		default:
			fmt.Fprintf(stderr, "ctrsp version: unexpected argument %q\n", a)
			return exitUsage
		}
	}
	fmt.Fprint(stdout, versionText())
	if !check {
		return exitOK
	}
	latest, err := fetchLatest(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp version --check: cannot read the latest version: %v\n", err)
		return exitInvalid
	}
	fmt.Fprint(stdout, versionCheckText(currentVersion(), latest))
	return exitOK
}

const versionUsage = `usage: ctrsp version [--check]

Prints the version, commit and the Go and go-containerregistry versions.

  --check   also ask the download host (get.beta.containersplice.org) for the latest
            release and say whether this version is up to date. This is the only
            time ctrsp asks for it: the request carries no install ID and nothing
            about your builds (the host logs it like any download, with your IP
            address), and builds never make it. Exit code 1 if the host cannot be
            reached.
`
