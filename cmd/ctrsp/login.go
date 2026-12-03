package main

// ctrsp login / logout (D-131): store registry credentials in the same
// config.json, format and credential helpers as `docker login`, so ctrsp,
// docker and crane share logins. The password is read from stdin only,
// checked against the registry before it is saved, and never printed.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/credentials"
	"github.com/docker/cli/cli/config/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

const loginUsage = `usage: ctrsp login REGISTRY -u USER --password-stdin
       ctrsp logout REGISTRY

login checks USER and the password read from stdin against REGISTRY and saves
them where "docker login" does: $DOCKER_CONFIG/config.json (default
~/.docker/config.json, mode 0600), or the credsStore / credHelpers set there.
docker, crane and ctrsp then share the login. The password is never printed.
Docker Hub names (docker.io, index.docker.io, registry-1.docker.io) are saved
as "https://index.docker.io/v1/", as docker does.

  -u, --username USER   user name
  --password-stdin      read the password from stdin (required)

example (Amazon ECR):
  aws ecr get-login-password | ctrsp login ACCOUNT.dkr.ecr.REGION.amazonaws.com -u AWS --password-stdin

logout removes the saved credentials for REGISTRY.
`

// Test hooks.
var (
	loginStdin     io.Reader         = os.Stdin
	loginTransport http.RoundTripper = http.DefaultTransport
)

const hubKey = "https://index.docker.io/v1/"

// loginKey returns the registry for verification and the key docker uses in
// config.json.
func loginKey(arg string) (name.Registry, string, error) {
	host := credentials.ConvertToHostname(strings.TrimSpace(arg))
	if host == "" {
		return name.Registry{}, "", errors.New("empty registry name")
	}
	reg, err := name.NewRegistry(host)
	if err != nil {
		return name.Registry{}, "", err
	}
	switch host {
	case "docker.io", "index.docker.io", "registry-1.docker.io":
		return reg, hubKey, nil
	}
	return reg, host, nil
}

func parseRegistryArgs(cmd string, args []string, stderr io.Writer) (*flag.FlagSet, []string, bool, string, bool) {
	fs := flag.NewFlagSet("ctrsp "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	var user string
	var stdin bool
	if cmd == "login" {
		fs.StringVar(&user, "u", "", "user")
		fs.StringVar(&user, "username", "", "user")
		fs.BoolVar(&stdin, "password-stdin", false, "read password from stdin")
	}
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return fs, nil, false, "", false
	}
	return fs, pos, stdin, user, true
}

func loginCmd(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprint(stdout, loginUsage)
			return exitOK
		}
		if a == "-p" || a == "--password" || strings.HasPrefix(a, "-p=") || strings.HasPrefix(a, "--password=") {
			fmt.Fprint(stderr, "ctrsp login: a password on the command line is not accepted; pipe it to --password-stdin\n")
			return exitUsage
		}
	}
	_, pos, stdin, user, ok := parseRegistryArgs("login", args, stderr)
	if !ok {
		fmt.Fprint(stderr, "run \"ctrsp help login\" for usage\n")
		return exitUsage
	}
	switch {
	case len(pos) != 1:
		fmt.Fprintf(stderr, "ctrsp login: need exactly one REGISTRY\n\n%s", loginUsage)
		return exitUsage
	case user == "":
		fmt.Fprint(stderr, "ctrsp login: -u USER is required\n")
		return exitUsage
	case !stdin:
		fmt.Fprint(stderr, "ctrsp login: --password-stdin is required (ctrsp does not prompt)\n")
		return exitUsage
	}
	reg, key, err := loginKey(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp login: invalid registry %q: %v\n", pos[0], err)
		return exitUsage
	}
	pw, err := readPassword(loginStdin)
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp login: %v\n", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := verifyLogin(ctx, reg, user, pw); err != nil {
		fmt.Fprintf(stderr, "ctrsp login: %s: %v\n", reg.RegistryStr(), err)
		return 1
	}
	cf, err := config.Load(dockerConfigDir())
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp login: reading %s: %v\n", dockerConfigDir(), err)
		return exitUsage
	}
	// Narrow an existing wider mode before writing (Save keeps the old mode).
	if err := restrictMode(cf); err != nil {
		fmt.Fprintf(stderr, "ctrsp login: %v\n", err)
		return exitUsage
	}
	if err := cf.GetCredentialsStore(key).Store(types.AuthConfig{
		Username: user, Password: pw, ServerAddress: key,
	}); err != nil {
		fmt.Fprintf(stderr, "ctrsp login: saving credentials: %v\n", err)
		return exitUsage
	}
	if err := restrictMode(cf); err != nil {
		fmt.Fprintf(stderr, "ctrsp login: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(stdout, "Login succeeded: %s\n", key)
	return exitOK
}

func logoutCmd(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprint(stdout, loginUsage)
			return exitOK
		}
	}
	_, pos, _, _, ok := parseRegistryArgs("logout", args, stderr)
	if !ok {
		fmt.Fprint(stderr, "run \"ctrsp help logout\" for usage\n")
		return exitUsage
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "ctrsp logout: need exactly one REGISTRY\n\n%s", loginUsage)
		return exitUsage
	}
	_, key, err := loginKey(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp logout: invalid registry %q: %v\n", pos[0], err)
		return exitUsage
	}
	cf, err := config.Load(dockerConfigDir())
	if err != nil {
		fmt.Fprintf(stderr, "ctrsp logout: reading %s: %v\n", dockerConfigDir(), err)
		return exitUsage
	}
	// Like docker: also erase legacy keys that name the same host (https://host, http://host/v2/ ...).
	keys := []string{key}
	for k := range cf.GetAuthConfigs() {
		if k != key && credentials.ConvertToHostname(k) == credentials.ConvertToHostname(key) {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if err := cf.GetCredentialsStore(k).Erase(k); err != nil {
			fmt.Fprintf(stderr, "ctrsp logout: removing credentials for %s: %v\n", k, err)
			return exitUsage
		}
	}
	fmt.Fprintf(stdout, "Removing login credentials for %s\n", key)
	return exitOK
}

// dockerConfigDir is $DOCKER_CONFIG or ~/.docker, read on every call
// (config.Dir caches the first value for the life of the process).
func dockerConfigDir() string {
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		return d
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return config.Dir()
	}
	return filepath.Join(h, ".docker")
}

// readPassword reads one password from r: the whole input, without trailing
// newlines (as docker --password-stdin).
func readPassword(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(bufio.NewReader(r), 64<<10+1))
	if err != nil {
		return "", fmt.Errorf("reading password from stdin: %v", err)
	}
	if len(b) > 64<<10 {
		return "", errors.New("password on stdin is longer than 64 KiB")
	}
	// As docker: drop one trailing "\n", then one "\r".
	pw := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if pw == "" {
		return "", errors.New("empty password on stdin")
	}
	return pw, nil
}

// verifyLogin authenticates to the registry's /v2/ endpoint with the given
// credentials (token exchange for bearer registries, basic auth otherwise).
func verifyLogin(ctx context.Context, reg name.Registry, user, pw string) error {
	auth := authn.FromConfig(authn.AuthConfig{Username: user, Password: pw})
	rt, err := transport.NewWithContext(ctx, reg, auth, loginTransport, nil)
	if err != nil {
		return redact(err, pw)
	}
	u := fmt.Sprintf("%s://%s/v2/", reg.Scheme(), reg.RegistryStr())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: rt}).Do(req)
	if err != nil {
		return redact(err, pw)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("login failed: user name or password rejected (nothing saved)")
	default:
		return fmt.Errorf("login check returned HTTP %d (nothing saved)", resp.StatusCode)
	}
}

// redact removes the password from an error text in case a library echoes it.
func redact(err error, pw string) error {
	s := err.Error()
	if pw != "" && strings.Contains(s, pw) {
		s = strings.ReplaceAll(s, pw, "***")
	}
	return errors.New(s + " (nothing saved)")
}

// restrictMode makes config.json mode 0600 when ctrsp wrote credentials into
// it (docker keeps an existing file's mode; ctrsp does not keep a wider one).
func restrictMode(cf *configfile.ConfigFile) error {
	fi, err := os.Stat(cf.Filename)
	if err != nil {
		return nil // credentials went to a helper; no file was written
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(cf.Filename, 0o600); err != nil {
			return fmt.Errorf("setting mode 0600 on %s: %v", cf.Filename, err)
		}
	}
	return nil
}
