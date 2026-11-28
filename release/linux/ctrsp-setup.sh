#!/bin/sh
# ctrsp-setup: install the ctrsp binary on Linux and macOS (amd64, arm64). D-075, D-119.
#
#   curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh
#   curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh -s -- --version v0.1.0 --dir ~/bin
#
# Downloads ctrsp and SHA256SUMS over HTTPS from the same host, checks the SHA-256, installs to /usr/local/bin when run
# as root, else ~/.local/bin. Needs curl or wget, and sha256sum or shasum. Changes nothing else on the machine.
# Environment: CTRSP_VERSION, CTRSP_INSTALL_DIR, CTRSP_BASE_URL (for tests).
#
# Everything is inside main(), called on the last line, so a download cut off half-way runs nothing.

set -eu

main() {
  base="${CTRSP_BASE_URL:-https://get.beta.containersplice.org}"
  version="${CTRSP_VERSION:-}"
  dir="${CTRSP_INSTALL_DIR:-}"

  while [ $# -gt 0 ]; do
    case "$1" in
      --version) [ $# -ge 2 ] || die "--version needs a value"; version="$2"; shift 2 ;;
      --dir) [ $# -ge 2 ] || die "--dir needs a value"; dir="$2"; shift 2 ;;
      -h|--help) echo "usage: ctrsp-setup [--version vX.Y.Z] [--dir DIR]   (env: CTRSP_VERSION, CTRSP_INSTALL_DIR)"; return 0 ;;
      *) die "unknown argument: $1 (try --help)" ;;
    esac
  done

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "only Linux and macOS are supported by this script (this is $(uname -s)); on Windows use ctrsp-setup.ps1" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "unsupported CPU $(uname -m): only amd64 and arm64" ;;
  esac

  # https only; plain http only for a local test server.
  case "$base" in
    https://*) proto='=https'; wget_https=--https-only ;;
    http://127.0.0.1:*|http://localhost:*) proto='=http,https'; wget_https= ;;
    *) die "CTRSP_BASE_URL must be https" ;;
  esac
  if command -v curl >/dev/null 2>&1; then
    fetch() { curl -fsSL --proto "$proto" --proto-redir '=https' --tlsv1.2 --retry 3 -o "$2" "$1"; }
  elif command -v wget >/dev/null 2>&1; then
    # curl is preferred: wget cannot limit redirect protocols. The SHA-256 check applies either way.
    # GNU wget: TLS 1.2 minimum; BusyBox wget has no such option.
    wget_tls=; if wget --help 2>&1 | grep -q -- --secure-protocol; then wget_tls=--secure-protocol=TLSv1_2; fi
    # shellcheck disable=SC2086 # empty options must vanish, not become ""
    fetch() { wget -q $wget_https $wget_tls -O "$2" "$1"; }
  else
    die "needs curl or wget"
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    sha() { sha256sum "$1" | cut -d' ' -f1; }
  elif command -v shasum >/dev/null 2>&1; then
    sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
  else
    die "needs sha256sum or shasum"
  fi

  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 130' INT TERM

  if [ -z "$version" ]; then
    fetch "$base/ctrsp/latest" "$tmp/latest" || die "cannot read $base/ctrsp/latest"
    version="$(tr -d ' \r\n' <"$tmp/latest")"
  fi
  case "$version" in v[0-9]*) ;; *) die "bad version '$version' (expected vX.Y.Z)" ;; esac
  case "$version" in *[!A-Za-z0-9.+-]*) die "bad version '$version'" ;; esac

  file="ctrsp-$os-$arch"
  url="$base/ctrsp/$version"
  echo "ctrsp-setup: downloading ctrsp $version for $os/$arch"
  fetch "$url/$file" "$tmp/$file" || die "download failed: $url/$file"
  fetch "$url/SHA256SUMS" "$tmp/SHA256SUMS" || die "download failed: $url/SHA256SUMS"

  want="$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")"
  [ -n "$want" ] || die "$file is not listed in SHA256SUMS"
  got="$(sha "$tmp/$file")"
  [ "$got" = "$want" ] || die "SHA-256 mismatch for $file: got $got, want $want"
  echo "ctrsp-setup: SHA-256 ok ($got)"

  if [ -z "$dir" ]; then
    if [ "$(id -u)" = 0 ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
  fi
  mkdir -p "$dir"
  chmod 0755 "$tmp/$file"
  # Copy next to the target, then rename: atomic, and works while an old ctrsp is running.
  cp "$tmp/$file" "$dir/.ctrsp.tmp.$$"
  mv -f "$dir/.ctrsp.tmp.$$" "$dir/ctrsp"
  echo "ctrsp-setup: installed $dir/ctrsp"
  "$dir/ctrsp" version || true

  case ":$PATH:" in
    *":$dir:"*) ;;
    *) echo "ctrsp-setup: note: $dir is not on PATH; add it, e.g. export PATH=\"$dir:\$PATH\"" ;;
  esac
}

die() { echo "ctrsp-setup: error: $*" >&2; exit 1; }

main "$@"
