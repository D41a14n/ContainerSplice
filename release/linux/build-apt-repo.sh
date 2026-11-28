#!/usr/bin/env bash
# Build (or update) a signed, static apt repository tree from one or more .deb files.
#
# The tree can be served by any static file host. Nothing is uploaded or published by this script.
#
#   build-apt-repo.sh --repo DIR --sign-key KEY [--sign-key KEY2] [options] [FILE.deb ...]
#
#   --repo DIR          repository root; created if missing. Packages already in DIR/pool are kept, so calling the
#                       script again with a newer .deb adds a version.
#   --sign-key KEY      gpg key (fingerprint) that signs the index. Repeat for a key-rotation overlap: the index
#                       then carries one signature per key and clients that trust either key accept it.
#                       Append "!" to a fingerprint to force that exact (sub)key.
#   --suite NAME        default: stable
#   --component NAME    default: main
#   --origin TEXT       default: ContainerSplice
#   --label TEXT        default: ContainerSplice
#   --keep N            keep only the N newest versions per package and architecture (default 0 = keep all)
#   --valid-days N      write Valid-Until N days ahead (default 0 = no Valid-Until; see docs/release/linux.md)
#   --keyring-name NAME default: containersplice-archive-keyring (public key written as NAME.pgp and NAME.asc)
#
# Environment: GNUPGHOME selects the keyring that holds the private key. APT_REPO_PASSPHRASE_FILE, if set, is a
# file with the key passphrase (loopback pinentry). SOURCE_DATE_EPOCH is honoured by gzip -n / xz only; the Release
# file always carries the current date, as apt expects.
#
# Needs: dpkg-deb, apt-ftparchive (package apt-utils), gpg, gpgv, gzip, xz.
#
# Layout written (the form apt and the Debian wiki "DebianRepository/Format" describe):
#   DIR/pool/<component>/<p>/<package>/<package>_<version>_<arch>.deb
#   DIR/dists/<suite>/<component>/binary-<arch>/Packages{,.gz,.xz}
#   DIR/dists/<suite>/{Release,Release.gpg,InRelease}
#   DIR/<keyring-name>.pgp (binary) and .asc (armored)
set -euo pipefail

die() { echo "build-apt-repo: $*" >&2; exit 2; }

repo="" suite="stable" component="main" origin="ContainerSplice" label="ContainerSplice"
keep=0 valid_days=0 keyring_name="containersplice-archive-keyring"
sign_keys=() debs=()

while [ $# -gt 0 ]; do
  case "$1" in
    --repo) repo="${2:?}"; shift 2 ;;
    --sign-key) sign_keys+=("${2:?}"); shift 2 ;;
    --suite) suite="${2:?}"; shift 2 ;;
    --component) component="${2:?}"; shift 2 ;;
    --origin) origin="${2:?}"; shift 2 ;;
    --label) label="${2:?}"; shift 2 ;;
    --keep) keep="${2:?}"; shift 2 ;;
    --valid-days) valid_days="${2:?}"; shift 2 ;;
    --keyring-name) keyring_name="${2:?}"; shift 2 ;;
    -h|--help) sed -n '2,31p' "$0"; exit 0 ;;
    --) shift; while [ $# -gt 0 ]; do debs+=("$1"); shift; done ;;
    -*) die "unknown option $1" ;;
    *) debs+=("$1"); shift ;;
  esac
done

[ -n "$repo" ] || die "--repo is required"
[ "${#sign_keys[@]}" -gt 0 ] || die "at least one --sign-key is required (an unsigned repository is never written)"
case "$keep$valid_days" in *[!0-9]*) die "--keep and --valid-days take a non-negative integer" ;; esac
for name in "$suite" "$component" "$keyring_name"; do
  case "$name" in ""|*[!A-Za-z0-9._-]*) die "invalid name: $name" ;; esac
done
for tool in dpkg-deb dpkg apt-ftparchive gpg gpgv gzip xz sha256sum; do
  command -v "$tool" >/dev/null || die "missing tool: $tool"
done

mkdir -p "$repo"
repo="$(cd "$repo" && pwd)"

# 1. Copy the packages into the pool under their Debian file name. A published file is never replaced by
#    different bytes: apt clients and mirrors cache by name, and a silent swap looks like tampering.
for deb in ${debs[@]+"${debs[@]}"}; do
  [ -f "$deb" ] || die "not a file: $deb"
  pkg="$(dpkg-deb -f "$deb" Package)"
  ver="$(dpkg-deb -f "$deb" Version)"
  arch="$(dpkg-deb -f "$deb" Architecture)"
  case "$pkg" in ""|*[!a-z0-9.+-]*) die "$deb: unexpected package name '$pkg'" ;; esac
  case "$ver" in ""|*[!A-Za-z0-9.+~-]*) die "$deb: unexpected version '$ver' (epochs are not supported)" ;; esac
  case "$arch" in ""|*[!a-z0-9-]*) die "$deb: unexpected architecture '$arch'" ;; esac
  dir="$repo/pool/$component/${pkg:0:1}/$pkg"
  dest="$dir/${pkg}_${ver}_${arch}.deb"
  mkdir -p "$dir"
  if [ -e "$dest" ]; then
    if [ "$(sha256sum < "$dest")" != "$(sha256sum < "$deb")" ]; then
      die "$dest already exists with different content; a released version is immutable, bump the version"
    fi
  else
    cp "$deb" "$dest"
    chmod 0644 "$dest"
  fi
done

[ -d "$repo/pool/$component" ] || die "no packages: give at least one .deb or an existing pool"

# 2. Optional pruning: keep the N newest versions per package and architecture.
if [ "$keep" -gt 0 ]; then
  for dir in "$repo/pool/$component"/*/*/; do
    pkg="$(basename "$dir")"
    for arch in $(for f in "$dir"*.deb; do dpkg-deb -f "$f" Architecture; done | sort -u); do
      sorted=()
      for f in "$dir${pkg}"_*_"${arch}.deb"; do
        v="$(dpkg-deb -f "$f" Version)"
        placed=0
        for i in ${sorted[@]+"${!sorted[@]}"}; do
          if dpkg --compare-versions "$v" gt "${sorted[$i]}"; then
            sorted=(${sorted[@]+"${sorted[@]:0:$i}"} "$v" "${sorted[@]:$i}")
            placed=1
            break
          fi
        done
        [ "$placed" = 1 ] || sorted+=("$v")
      done
      for v in ${sorted[@]+"${sorted[@]:$keep}"}; do
        echo "build-apt-repo: pruning ${pkg} ${v} ${arch} (--keep $keep)"
        rm -f "$dir${pkg}_${v}_${arch}.deb"
      done
    done
  done
fi

# 3. Package indexes, one per architecture found in the pool. Paths in the index are relative to the repository root.
cd "$repo"
archs="$(find "pool/$component" -name '*.deb' -exec dpkg-deb -f {} Architecture \; | sort -u | tr '\n' ' ')"
archs="${archs% }"
[ -n "$archs" ] || die "pool is empty"

rm -rf "dists/$suite"
for arch in $archs; do
  d="dists/$suite/$component/binary-$arch"
  mkdir -p "$d"
  apt-ftparchive --arch "$arch" packages "pool/$component" > "$d/Packages"
  [ -s "$d/Packages" ] || die "empty index for $arch"
  gzip -9nk "$d/Packages"
  xz -k "$d/Packages"
done

# 4. Release file (hashes of every index). Written outside dists/ first so it does not list itself.
release_opts=(
  -o "APT::FTPArchive::Release::Origin=$origin"
  -o "APT::FTPArchive::Release::Label=$label"
  -o "APT::FTPArchive::Release::Suite=$suite"
  -o "APT::FTPArchive::Release::Codename=$suite"
  -o "APT::FTPArchive::Release::Architectures=$archs"
  -o "APT::FTPArchive::Release::Components=$component"
  -o "APT::FTPArchive::Release::Description=$label apt repository"
)
if [ "$valid_days" -gt 0 ]; then
  release_opts+=(-o "APT::FTPArchive::Release::ValidTime=$((valid_days * 86400))")
fi
tmp_release="$(mktemp)"
trap 'rm -f "$tmp_release"' EXIT
apt-ftparchive "${release_opts[@]}" release "dists/$suite" > "$tmp_release"
mv "$tmp_release" "dists/$suite/Release"
chmod 0644 "dists/$suite/Release"

# 5. Sign: InRelease (inline, what current apt fetches first) and Release.gpg (detached, for older clients).
gpg_opts=(--batch --yes --no-tty --digest-algo SHA512)
if [ -n "${APT_REPO_PASSPHRASE_FILE:-}" ]; then
  gpg_opts+=(--pinentry-mode loopback --passphrase-file "$APT_REPO_PASSPHRASE_FILE")
fi
signers=() export_ids=()
for k in "${sign_keys[@]}"; do
  signers+=(--local-user "$k")
  export_ids+=("${k%!}")
done
gpg "${gpg_opts[@]}" "${signers[@]}" --clearsign --output "dists/$suite/InRelease" "dists/$suite/Release"
gpg "${gpg_opts[@]}" "${signers[@]}" --armor --detach-sign --output "dists/$suite/Release.gpg" "dists/$suite/Release"

# 6. Public key(s) for clients: binary .pgp (the form the Debian wiki asks for) and an armored copy.
gpg --batch --yes --export-options export-minimal --export "${export_ids[@]}" > "$keyring_name.pgp"
gpg --batch --yes --export-options export-minimal --armor --export "${export_ids[@]}" > "$keyring_name.asc"
[ -s "$keyring_name.pgp" ] || die "public key export is empty"

# 7. Self-check with the exported public key only, the way a client verifies it.
gpgv --quiet --keyring "./$keyring_name.pgp" "dists/$suite/InRelease" 2>/dev/null \
  || die "self-check failed: InRelease does not verify against $keyring_name.pgp"
gpgv --quiet --keyring "./$keyring_name.pgp" "dists/$suite/Release.gpg" "dists/$suite/Release" 2>/dev/null \
  || die "self-check failed: Release.gpg does not verify against $keyring_name.pgp"

echo "build-apt-repo: $repo suite=$suite component=$component architectures='$archs' signatures=${#sign_keys[@]}"
find "pool/$component" -name '*.deb' | sort | sed 's/^/build-apt-repo:   /'
