# ContainerSplice

[![CI](https://github.com/D41a14n/ContainerSplice/actions/workflows/ci.yml/badge.svg)](https://github.com/D41a14n/ContainerSplice/actions/workflows/ci.yml)
[![CodeQL](https://github.com/D41a14n/ContainerSplice/actions/workflows/codeql.yml/badge.svg)](https://github.com/D41a14n/ContainerSplice/actions/workflows/codeql.yml)
[![Security](https://github.com/D41a14n/ContainerSplice/actions/workflows/security.yml/badge.svg)](https://github.com/D41a14n/ContainerSplice/actions/workflows/security.yml)
[![Fuzz](https://github.com/D41a14n/ContainerSplice/actions/workflows/fuzz.yml/badge.svg)](https://github.com/D41a14n/ContainerSplice/actions/workflows/fuzz.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/D41a14n/ContainerSplice/badge)](https://scorecard.dev/viewer/?uri=github.com/D41a14n/ContainerSplice)

ContainerSplice assembles container images from files and image metadata using
the non-executing subset of the Dockerfile language. It uses go-containerregistry
and never executes `RUN` instructions. The command is `ctrsp`.

It runs on Linux, macOS and Windows. On Windows it builds Linux container images directly: no Docker, no WSL,
no virtual machine.

**Website:** https://beta.containersplice.org (install, supported instructions, safety, how to verify a release).

**Status: public beta.** Builds are signed with beta keys; production releases will use new keys, which an update
of these packages installs for you.

## Install

Linux (amd64, arm64), macOS (Apple silicon, Intel) and Windows (x64, arm64). All downloads come from
`https://get.beta.containersplice.org`.

### Linux and macOS: setup script

```bash
curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh
```

Checks the SHA-256 checksum, then installs to `/usr/local/bin` when run as root, else `~/.local/bin`.
Options: `sh -s -- --version vX.Y.Z --dir DIR`. On macOS the beta binary is not signed by Apple: installed this
way it runs, but a copy downloaded in a web browser is blocked when it first starts.

### Debian, Ubuntu (apt)

```bash
sudo install -d -m 0755 /etc/apt/keyrings
sudo curl -fsSL https://get.beta.containersplice.org/apt/containersplice-archive-keyring.pgp \
  -o /etc/apt/keyrings/containersplice-archive-keyring.pgp
sudo tee /etc/apt/sources.list.d/containersplice.sources >/dev/null <<'EOF'
Types: deb
URIs: https://get.beta.containersplice.org/apt
Suites: stable
Components: main
Signed-By: /etc/apt/keyrings/containersplice-archive-keyring.pgp
EOF
sudo apt-get update && sudo apt-get install ctrsp
```

### Fedora, RHEL family, Amazon Linux (dnf, yum)

```bash
sudo curl -fsSL https://get.beta.containersplice.org/rpm/containersplice.repo -o /etc/yum.repos.d/containersplice.repo
sudo dnf install ctrsp
```

On Amazon Linux 2 use `yum`. dnf asks once to trust the ContainerSplice beta key.

### openSUSE (zypper)

```bash
sudo zypper addrepo https://get.beta.containersplice.org/rpm/containersplice.repo
sudo zypper install ctrsp
```

### Alpine (apk)

```sh
wget -O /etc/apk/keys/containersplice-beta.rsa.pub https://get.beta.containersplice.org/apk/containersplice-beta.rsa.pub
echo https://get.beta.containersplice.org/apk >> /etc/apk/repositories
apk add ctrsp
```

### Windows (PowerShell)

```powershell
irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex
```

Installs to `%ProgramFiles%\ctrsp` as administrator, else `%LOCALAPPDATA%\Programs\ctrsp`, and adds it to PATH.

### Check the install

```bash
ctrsp version
```

`ctrsp version --check` also says whether a newer version exists (it downloads one small file from the download host,
only when you run it).

To check that a download is the one built from this repository (checksum, GitHub attestation, rebuild with the same
bytes), see [Verify a release](https://beta.containersplice.org/verify.html).

## Use

```bash
ctrsp check -f Dockerfile                          # is this Dockerfile supported?
ctrsp build --layout ./image .                     # build into an OCI layout directory
ctrsp build -t registry.example.com/app:1 --push . # build and push to a registry
ctrsp build -t app:1 -o type=docker,dest=app.tar . # image archive for: docker load -i app.tar
ctrsp build -h                                     # all options
```

Log in to a registry without Docker: `echo "$TOKEN" | ctrsp login ghcr.io -u USER --password-stdin`. ctrsp uses the
same credentials as `docker login` and `crane auth login` (`~/.docker/config.json`, including credential helpers), in
both directions. See [Registry login](docs/language.md#registry-login-ctrsp-login).

Supported instructions and known differences from Docker are listed in
[the language reference](docs/language.md) and [the ONBUILD policy](docs/ONBUILD.md).
Features marked Experimental have not passed [the gate](docs/FEATURE-GATE.md) yet.

## Build from source

Each ctrsp version is built with exactly one Go version: the one named in `go.mod` (`./ctrsp version` prints both).
Building with any other Go version is not supported. It may work, but the compressed layers, and so the image digests,
can differ from those of the released ctrsp.

```bash
go build -o ctrsp ./cmd/ctrsp
./ctrsp version
```

The Go module is `containersplice.org/containersplice`; `go install` with that path is not available during the beta.

## Website source

The source of the website is in `site/`. `python3 site/build.py` builds it and `python3 site/check.py` checks it.
