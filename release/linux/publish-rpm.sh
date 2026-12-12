#!/usr/bin/env bash
# Package a published ctrsp version as signed .rpm and add it to the signed rpm repository at
# $BASE_URL/rpm: get.beta by default, get.testing with BASE_URL (D-092). One repository for dnf, yum and zypper: Amazon Linux,
# RHEL/Rocky/Alma 8+, Fedora, openSUSE.
#
#   release/linux/publish-rpm.sh v0.0.1-test
#   DRY_RUN=1 release/linux/publish-rpm.sh v0.0.1-test   # build the repository in out/rpm, upload nothing
#
# Takes the binaries publish-downloads.sh built for the same version (out/downloads/<version>). Signs each .rpm (nFPM)
# and the repository index repodata/repomd.xml (detached, repomd.xml.asc) with the RSA key from Secrets Manager,
# imported into a temporary GNUPGHOME in /dev/shm and removed at exit. The index is built by createrepo_c in a
# Fedora container (Docker), so the runner needs no extra package. Upload order: packages (never change), metadata,
# then repomd.xml and its signature; CloudFront is invalidated for the index. Metadata is gzip, not zstd, so
# yum on Amazon Linux 2 and dnf on RHEL 8 can read it.
# Needs: Go (installs the pinned nFPM), Docker, gpg, gpgv, AWS CLI.
set -euo pipefail

version="${1:?usage: publish-rpm.sh vX.Y.Z}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]+)?$ ]] || { echo "bad version: $version" >&2; exit 2; }
BUCKET="${BUCKET:?set BUCKET to the download bucket}"
SECRET="${SECRET:-containersplice/beta/rpm-signing-key}"
NFPM_VERSION="${NFPM_VERSION:-v2.49.0}"
CREATEREPO_IMAGE="${CREATEREPO_IMAGE:-fedora:43}"
BASE_URL="${BASE_URL:-https://get.beta.containersplice.org}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
bins="$root/out/downloads/$version"
pubkey="${PUBKEY:-$root/release/linux/keys/beta/containersplice-rpm.asc}"
work="$root/out/rpm"

if [[ -n "$(git -C "$root" status --porcelain)" && "${ALLOW_DIRTY:-0}" != 1 ]]; then
  echo "refused: uncommitted or untracked files in $root" >&2; exit 1
fi
[[ -f "$bins/SHA256SUMS" ]] || { echo "run publish-downloads.sh $version first (no $bins)" >&2; exit 1; }
(cd "$bins" && sha256sum -c --quiet SHA256SUMS)
[[ -f "$pubkey" ]] || { echo "no public key at $pubkey (run rpm-key-create.sh)" >&2; exit 1; }

rm -rf "$work" && mkdir -p "$work/stage" "$work/rpms" "$work/repo/packages"

# nFPM writes a pre-release 0.0.1-test as 0.0.1~test. Released packages never change (cached as immutable).
[[ "$version" != *+* ]] || { echo "refused: +build versions are not mapped to rpm versions" >&2; exit 2; }
rpmv="${version#v}"; rpmv="${rpmv/-/\~}"
if [[ "${DRY_RUN:-0}" != 1 ]]; then
  # An empty prefix makes `aws s3 ls` exit 1 with no output; a message on stderr or another exit code is a real error.
  rc=0; listing="$(aws s3 ls "s3://$BUCKET/rpm/packages/" 2>"$work/ls.err")" || rc=$?
  if [[ $rc -gt 1 || ( $rc -eq 1 && -s "$work/ls.err" ) ]]; then
    echo "cannot list s3://$BUCKET/rpm/packages/ (exit $rc): $(cat "$work/ls.err")" >&2; exit 1
  fi
  existing="$(awk '{print $4}' <<<"$listing" | grep -F "ctrsp-${rpmv}-" || true)"
  [[ -z "$existing" ]] || { echo "refused: $version is already in the rpm repository: $existing" >&2; exit 1; }
fi

tmpbase=/dev/shm
if [[ ! -d $tmpbase || ! -w $tmpbase ]]; then
  [[ "${ALLOW_DISK_TMP:-0}" == 1 ]] || { echo "refused: /dev/shm not writable (ALLOW_DISK_TMP=1 to use disk)" >&2; exit 1; }
  tmpbase="${TMPDIR:-/tmp}"
fi
GNUPGHOME="$(mktemp -d "$tmpbase/rpm-sign.XXXXXX")"; export GNUPGHOME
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
aws secretsmanager get-secret-value --secret-id "$SECRET" --query SecretString --output text >"$GNUPGHOME/secret.asc"
gpg --batch --quiet --import "$GNUPGHOME/secret.asc"
# awk reads all of gpg's output (no exit at the first match): under pipefail a cut-off gpg would fail the release.
fpr="$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1=="fpr" && !n++ {print $10}')"
want="$(gpg --batch --with-colons --show-keys "$pubkey" | awk -F: '$1=="fpr" && !n++ {print $10}')"
[[ -n "$fpr" && "$fpr" == "$want" ]] || { echo "secret key '$fpr' does not match committed public key $want" >&2; exit 1; }

# nFPM config: release/linux/nfpm.yaml plus the rpm signature key (the copy lives in tmpfs too).
{ cat "$root/release/linux/nfpm.yaml"; printf 'rpm:\n  signature:\n    key_file: %s\n' "$GNUPGHOME/secret.asc"; } \
  >"$GNUPGHOME/nfpm.yaml"
GOBIN="$work/bin" go install "github.com/goreleaser/nfpm/v2/cmd/nfpm@${NFPM_VERSION}"
cp "$root/LICENSE" "$root/NOTICE" "$root/THIRD_PARTY_NOTICES" "$work/stage/"
SOURCE_DATE_EPOCH="$(git -C "$root" log -1 --format=%ct "$version" 2>/dev/null || git -C "$root" log -1 --format=%ct)"
export SOURCE_DATE_EPOCH
for arch in amd64 arm64; do
  install -m 0755 "$bins/ctrsp-linux-$arch" "$work/stage/ctrsp"
  (cd "$work/stage" && ARCH="$arch" VERSION="${version#v}" "$work/bin/nfpm" package \
    --config "$GNUPGHOME/nfpm.yaml" --packager rpm --target "$work/rpms/")
done
ls -l "$work/rpms"

# Current repository (metadata and packages), so earlier versions stay listed.
aws s3 sync "s3://$BUCKET/rpm/" "$work/repo/" --only-show-errors --exclude 'containersplice*'
for f in "$work/rpms"/*.rpm; do
  [[ ! -e "$work/repo/packages/$(basename "$f")" ]] || { echo "refused: $(basename "$f") already exists" >&2; exit 1; }
  cp "$f" "$work/repo/packages/"
done

# chown runs whatever happens, so a failed run never leaves root-owned files that block the next `rm -rf`.
docker run --rm -v "$work/repo":/repo "$CREATEREPO_IMAGE" sh -c \
  "trap 'chown -R $(id -u):$(id -g) /repo' EXIT; dnf -q -y install createrepo_c >/dev/null && createrepo_c --version && createrepo_c --quiet --update --general-compress-type=gz /repo"

gpg --batch --yes --armor --local-user "$fpr" --detach-sign -o "$work/repo/repodata/repomd.xml.asc" "$work/repo/repodata/repomd.xml"
cp "$pubkey" "$work/repo/containersplice-rpm.asc"
cat >"$work/repo/containersplice.repo" <<EOF
[containersplice]
name=ContainerSplice
baseurl=$BASE_URL/rpm
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=$BASE_URL/rpm/containersplice-rpm.asc
type=rpm-md
metadata_expire=300
EOF

# Independent checks with only the committed public key.
gpg --batch --dearmor <"$pubkey" >"$work/trusted.gpg"
gpgv --keyring "$work/trusted.gpg" "$work/repo/repodata/repomd.xml.asc" "$work/repo/repodata/repomd.xml"
docker run --rm -v "$work":/w:ro "$CREATEREPO_IMAGE" sh -c 'rpm --import /w/repo/containersplice-rpm.asc && rpm -K /w/rpms/*.rpm'

if [[ "${DRY_RUN:-0}" == 1 ]]; then echo "DRY_RUN: repository in $work/repo, nothing uploaded"; exit 0; fi

aws s3 sync "$work/repo/packages/" "s3://$BUCKET/rpm/packages/" --only-show-errors \
  --content-type application/x-rpm --cache-control "public, max-age=31536000, immutable"
for f in containersplice-rpm.asc containersplice.repo; do
  aws s3 cp "$work/repo/$f" "s3://$BUCKET/rpm/$f" --only-show-errors --content-type text/plain --cache-control "public, max-age=300"
done
# Metadata files have content hashes in their names; repomd.xml (which names them) and its signature go last.
aws s3 sync "$work/repo/repodata/" "s3://$BUCKET/rpm/repodata/" --only-show-errors --exclude 'repomd.xml*' \
  --cache-control "public, max-age=31536000, immutable"
for f in repomd.xml repomd.xml.asc; do
  aws s3 cp "$work/repo/repodata/$f" "s3://$BUCKET/rpm/repodata/$f" --only-show-errors --cache-control "public, max-age=300"
done

dist="${DISTRIBUTION_ID:-$(aws cloudfront list-distributions \
  --query "DistributionList.Items[?contains(Aliases.Items, '${BASE_URL#https://}')].Id | [0]" --output text)}"
[[ -n "$dist" && "$dist" != None ]] || { echo "no CloudFront distribution for $BASE_URL" >&2; exit 1; }
aws cloudfront create-invalidation --distribution-id "$dist" \
  --paths '/rpm/repodata/repomd.xml*' '/rpm/containersplice-rpm.asc' '/rpm/containersplice.repo' \
  --query Invalidation.Id --output text
echo "published $version to $BASE_URL/rpm"
