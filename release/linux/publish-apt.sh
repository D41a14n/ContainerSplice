#!/usr/bin/env bash
# Package a published ctrsp version as .deb and add it to the signed apt repository at
# $BASE_URL/apt: get.beta by default, get.testing with BASE_URL (D-079).
#
#   release/linux/publish-apt.sh v0.0.1-test
#   DRY_RUN=1 release/linux/publish-apt.sh v0.0.1-test   # build the repository in out/apt, upload nothing
#
# Takes the binaries publish-downloads.sh built for the same version (out/downloads/<version>), so the .deb holds the
# same bytes as the direct download. Downloads the current repository from S3 (old versions are kept), adds the new
# packages with build-apt-repo.sh, signs with the key from Secrets Manager (imported into a temporary GNUPGHOME in
# /dev/shm, removed at exit), verifies with the committed public key, then uploads: pool files first (cached a year,
# never changed), then the indexes (cached 5 minutes) and invalidates them in CloudFront.
# Needs: Go (installs the pinned nFPM), apt-ftparchive, gpg, gpgv, xz, AWS CLI.
set -euo pipefail

version="${1:?usage: publish-apt.sh vX.Y.Z}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]+)?$ ]] || { echo "bad version: $version" >&2; exit 2; }
BUCKET="${BUCKET:?set BUCKET to the download bucket}"
SECRET="${SECRET:-containersplice/beta/apt-signing-key}"
NFPM_VERSION="${NFPM_VERSION:-v2.49.0}"
BASE_URL="${BASE_URL:-https://get.beta.containersplice.org}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
bins="$root/out/downloads/$version"
pubkey="${PUBKEY:-$root/release/linux/keys/beta/containersplice-archive-keyring.asc}"
work="$root/out/apt"

if [[ -n "$(git -C "$root" status --porcelain)" && "${ALLOW_DIRTY:-0}" != 1 ]]; then
  echo "refused: uncommitted or untracked files in $root" >&2; exit 1
fi
[[ -f "$bins/SHA256SUMS" ]] || { echo "run publish-downloads.sh $version first (no $bins)" >&2; exit 1; }
(cd "$bins" && sha256sum -c --quiet SHA256SUMS)
[[ -f "$pubkey" ]] || { echo "no public key at $pubkey (run apt-key-create.sh)" >&2; exit 1; }

rm -rf "$work" && mkdir -p "$work/stage" "$work/debs" "$work/repo"

# Released .deb files never change (cached as immutable): refuse a version already in the pool.
if [[ "${DRY_RUN:-0}" != 1 ]]; then
  # nFPM writes a pre-release 0.0.1-test as 0.0.1~test.
  debv="${version#v}"; debv="${debv/-/\~}"
  # An empty prefix makes `aws s3 ls` exit 1 with no output; a message on stderr or another exit code is a real error.
  rc=0; listing="$(aws s3 ls "s3://$BUCKET/apt/pool/" --recursive 2>"$work/ls.err")" || rc=$?
  if [[ $rc -gt 1 || ( $rc -eq 1 && -s "$work/ls.err" ) ]]; then
    echo "cannot list s3://$BUCKET/apt/pool/ (exit $rc): $(cat "$work/ls.err")" >&2; exit 1
  fi
  existing="$(awk '{print $4}' <<<"$listing" | grep -F "/ctrsp_${debv}_" || true)"
  [[ -z "$existing" ]] || { echo "refused: $version is already in the apt pool: $existing" >&2; exit 1; }
fi
GOBIN="$work/bin" go install "github.com/goreleaser/nfpm/v2/cmd/nfpm@${NFPM_VERSION}"
cp "$root/LICENSE" "$root/NOTICE" "$root/THIRD_PARTY_NOTICES" "$work/stage/"
# File times inside the .deb: the release tag's commit if the tag exists, else HEAD (clean tree checked above).
SOURCE_DATE_EPOCH="$(git -C "$root" log -1 --format=%ct "$version" 2>/dev/null || git -C "$root" log -1 --format=%ct)"
export SOURCE_DATE_EPOCH
for arch in amd64 arm64; do
  install -m 0755 "$bins/ctrsp-linux-$arch" "$work/stage/ctrsp"
  (cd "$work/stage" && ARCH="$arch" VERSION="${version#v}" "$work/bin/nfpm" package \
    --config "$root/release/linux/nfpm.yaml" --packager deb --target "$work/debs/")
done
ls -l "$work/debs"

# Current repository, so earlier versions stay in the index.
aws s3 sync "s3://$BUCKET/apt/" "$work/repo/" --only-show-errors

# The private key only ever lives in memory (tmpfs); a disk fallback needs ALLOW_DISK_TMP=1.
tmpbase=/dev/shm
if [[ ! -d $tmpbase || ! -w $tmpbase ]]; then
  [[ "${ALLOW_DISK_TMP:-0}" == 1 ]] || { echo "refused: /dev/shm not writable (ALLOW_DISK_TMP=1 to use disk)" >&2; exit 1; }
  tmpbase="${TMPDIR:-/tmp}"
fi
GNUPGHOME="$(mktemp -d "$tmpbase/apt-sign.XXXXXX")"; export GNUPGHOME
trap 'gpgconf --kill all >/dev/null 2>&1 || true; rm -rf "$GNUPGHOME"' EXIT
chmod 700 "$GNUPGHOME"
# D-094: only cs-release-signer (the public release workflow) may read the signing keys (docs/release/signing-keys.md).
if ! err=$(aws secretsmanager describe-secret --secret-id "$SECRET" --query ARN --output text 2>&1 >/dev/null); then
  echo "cannot reach $SECRET: $err" >&2; exit 1
fi
if ! err=$(aws secretsmanager get-secret-value --secret-id "$SECRET" --query VersionId --output text 2>&1 >/dev/null); then
  case "$err" in
    *AccessDenied*) echo "cannot read $SECRET: signing keys are readable only as cs-release-signer, in the public release workflow (docs/release/signing-keys.md)" >&2 ;;
    *) echo "cannot read $SECRET: $err" >&2 ;;
  esac
  exit 1
fi
aws secretsmanager get-secret-value --secret-id "$SECRET" --query SecretString --output text \
  | gpg --batch --quiet --import
# awk reads all of gpg's output (no exit at the first match): under pipefail a cut-off gpg would fail the release.
fpr="$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1=="fpr" && !n++ {print $10}')"
[[ -n "$fpr" ]] || { echo "no key in $SECRET" >&2; exit 1; }
# The secret must hold the key whose public part is committed.
want="$(gpg --batch --with-colons --show-keys "$pubkey" | awk -F: '$1=="fpr" && !n++ {print $10}')"
[[ "$fpr" == "$want" ]] || { echo "secret key $fpr does not match committed public key $want" >&2; exit 1; }

"$root/release/linux/build-apt-repo.sh" --repo "$work/repo" --sign-key "$fpr" "$work/debs"/*.deb

# Independent check with only the committed public key.
gpg --batch --dearmor <"$pubkey" >"$work/trusted.gpg"
gpgv --keyring "$work/trusted.gpg" "$work/repo/dists/stable/InRelease"
gpgv --keyring "$work/trusted.gpg" "$work/repo/dists/stable/Release.gpg" "$work/repo/dists/stable/Release"

if [[ "${DRY_RUN:-0}" == 1 ]]; then echo "DRY_RUN: repository in $work/repo, nothing uploaded"; exit 0; fi

aws s3 sync "$work/repo/pool/" "s3://$BUCKET/apt/pool/" --only-show-errors \
  --content-type application/vnd.debian.binary-package --cache-control "public, max-age=31536000, immutable"
for f in "$work/repo"/containersplice-archive-keyring.*; do
  aws s3 cp "$f" "s3://$BUCKET/apt/$(basename "$f")" --only-show-errors --cache-control "public, max-age=300"
done
# Packages files before the signed Release/InRelease that names their hashes.
aws s3 sync "$work/repo/dists/" "s3://$BUCKET/apt/dists/" --only-show-errors --exclude '*Release*' \
  --cache-control "public, max-age=300"
aws s3 sync "$work/repo/dists/" "s3://$BUCKET/apt/dists/" --only-show-errors --exclude '*' --include '*Release*' \
  --cache-control "public, max-age=300"

dist="${DISTRIBUTION_ID:-$(aws cloudfront list-distributions \
  --query "DistributionList.Items[?contains(Aliases.Items, '${BASE_URL#https://}')].Id | [0]" --output text)}"
[[ -n "$dist" && "$dist" != None ]] || { echo "no CloudFront distribution for $BASE_URL" >&2; exit 1; }
aws cloudfront create-invalidation --distribution-id "$dist" --paths '/apt/dists/*' '/apt/containersplice-archive-keyring.*' \
  --query Invalidation.Id --output text
echo "published $version to $BASE_URL/apt"
# Known (D-079): for up to 5 minutes a client with a cached old InRelease may see "Hash Sum mismatch" on the new
# Packages files; `apt update` again fixes it. Acquire-By-Hash would remove this; not done yet.
