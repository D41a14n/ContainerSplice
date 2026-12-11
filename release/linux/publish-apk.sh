#!/usr/bin/env bash
# Package a published ctrsp version as signed .apk and add it to the signed Alpine repository at
# $BASE_URL/apk: get.beta by default, get.testing with BASE_URL (D-110). The binary is static, so one repository serves every Alpine
# release; layout <base>/apk/<arch>/ with arch x86_64 and aarch64.
#
#   release/linux/publish-apk.sh v0.0.1-test
#   DRY_RUN=1 release/linux/publish-apk.sh v0.0.1-test   # build the repository in out/apk, upload nothing
#
# Takes the binaries publish-downloads.sh built for the same version (out/downloads/<version>). nFPM signs each .apk;
# `apk index` and `abuild-sign` in an Alpine container build and sign APKINDEX.tar.gz. The RSA key from Secrets
# Manager lives only in a temporary directory in /dev/shm (mounted read-only into the container), removed at exit.
# Needs: Go (installs the pinned nFPM), Docker, openssl, AWS CLI.
set -euo pipefail

version="${1:?usage: publish-apk.sh vX.Y.Z}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]+)?$ ]] || { echo "bad version: $version" >&2; exit 2; }
BUCKET="${BUCKET:?set BUCKET to the download bucket}"
SECRET="${SECRET:-containersplice/beta/apk-signing-key}"
NFPM_VERSION="${NFPM_VERSION:-v2.49.0}"
ALPINE_IMAGE="${ALPINE_IMAGE:-alpine:3.22}"
BASE_URL="${BASE_URL:-https://get.beta.containersplice.org}"
KEY_NAME="${KEY_NAME:-containersplice-beta.rsa.pub}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
bins="$root/out/downloads/$version"
pubkey="${KEYDIR:-$root/release/linux/keys/beta}/$KEY_NAME"
work="$root/out/apk"

if [[ -n "$(git -C "$root" status --porcelain)" && "${ALLOW_DIRTY:-0}" != 1 ]]; then
  echo "refused: uncommitted or untracked files in $root" >&2; exit 1
fi
[[ -f "$bins/SHA256SUMS" ]] || { echo "run publish-downloads.sh $version first (no $bins)" >&2; exit 1; }
(cd "$bins" && sha256sum -c --quiet SHA256SUMS)
[[ -f "$pubkey" ]] || { echo "no public key at $pubkey (run apk-key-create.sh)" >&2; exit 1; }

rm -rf "$work" && mkdir -p "$work/stage" "$work/repo"

# apk versions: nFPM turns 0.0.1-test into 0.0.1_test (apk has no "~"). apk also allows no dot inside a suffix:
# "_beta.2" is invalid and sorts wrongly (above "_beta3"), so v0.1.0-beta.2 is packaged as 0.1.0_beta2.
# Released packages never change.
[[ "$version" != *+* ]] || { echo "refused: +build versions are not mapped to apk versions" >&2; exit 2; }
nfpmv="$(sed -E 's/^v//; s/-([a-z]+)\.([0-9]+)$/-\1\2/' <<<"$version")"
apkv="${nfpmv/-/_}"
if [[ "${DRY_RUN:-0}" != 1 ]]; then
  # An empty prefix makes `aws s3 ls` exit 1 with no output; a message on stderr or another exit code is a real error.
  rc=0; listing="$(aws s3 ls "s3://$BUCKET/apk/" --recursive 2>"$work/ls.err")" || rc=$?
  if [[ $rc -gt 1 || ( $rc -eq 1 && -s "$work/ls.err" ) ]]; then
    echo "cannot list s3://$BUCKET/apk/ (exit $rc): $(cat "$work/ls.err")" >&2; exit 1
  fi
  existing="$(awk '{print $4}' <<<"$listing" | grep -E "/ctrsp-${apkv//./\\.}(-r[0-9]+)?\.apk$" || true)"
  [[ -z "$existing" ]] || { echo "refused: $version is already in the apk repository: $existing" >&2; exit 1; }
fi

tmpbase=/dev/shm
if [[ ! -d $tmpbase || ! -w $tmpbase ]]; then
  [[ "${ALLOW_DISK_TMP:-0}" == 1 ]] || { echo "refused: /dev/shm not writable (ALLOW_DISK_TMP=1 to use disk)" >&2; exit 1; }
  tmpbase="${TMPDIR:-/tmp}"
fi
keys="$(mktemp -d "$tmpbase/apk-sign.XXXXXX")"
trap 'rm -rf "$keys"' EXIT
chmod 700 "$keys"   # rootful Docker's root reads it through the bind mount; nobody else can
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
aws secretsmanager get-secret-value --secret-id "$SECRET" --query SecretString --output text >"$keys/key.pem"
chmod 600 "$keys/key.pem"
# The secret must hold the key whose public part is committed.
cmp -s <(openssl pkey -in "$keys/key.pem" -pubout) "$pubkey" \
  || { echo "secret key does not match committed public key $pubkey" >&2; exit 1; }
cp "$pubkey" "$keys/$KEY_NAME"

# key_name without ".rsa.pub": nFPM appends it.
{ cat "$root/release/linux/nfpm.yaml"; printf 'apk:\n  signature:\n    key_file: %s\n    key_name: %s\n' "$keys/key.pem" "${KEY_NAME%.rsa.pub}"; } \
  >"$keys/nfpm.yaml"
GOBIN="$work/bin" go install "github.com/goreleaser/nfpm/v2/cmd/nfpm@${NFPM_VERSION}"
cp "$root/LICENSE" "$root/NOTICE" "$root/THIRD_PARTY_NOTICES" "$work/stage/"
SOURCE_DATE_EPOCH="$(git -C "$root" log -1 --format=%ct "$version" 2>/dev/null || git -C "$root" log -1 --format=%ct)"
export SOURCE_DATE_EPOCH

# Current repository, so earlier versions stay in the index.
aws s3 sync "s3://$BUCKET/apk/" "$work/repo/" --only-show-errors --exclude "$KEY_NAME"
for pair in amd64:x86_64 arm64:aarch64; do
  goarch="${pair%%:*}" apkarch="${pair#*:}"
  mkdir -p "$work/repo/$apkarch"
  install -m 0755 "$bins/ctrsp-linux-$goarch" "$work/stage/ctrsp"
  (cd "$work/stage" && ARCH="$goarch" VERSION="$nfpmv" "$work/bin/nfpm" package \
    --config "$keys/nfpm.yaml" --packager apk --target "$work/new.apk")
  # apk downloads <name>-<pkgver>.apk with pkgver exactly as in the package (with -rN if nFPM ever adds one).
  pkgver="$(tar -xzOf "$work/new.apk" .PKGINFO 2>/dev/null | sed -n 's/^pkgver = //p')"
  [[ -n "$pkgver" ]] || { echo "no pkgver in the built package" >&2; exit 1; }
  dest="$work/repo/$apkarch/ctrsp-$pkgver.apk"
  [[ ! -e "$dest" ]] || { echo "refused: $(basename "$dest") already exists in the repository" >&2; exit 1; }
  mv "$work/new.apk" "$dest"
done

# Index per architecture, signed; then verify with the committed public key only.
# chown runs whatever happens, so a failed run never leaves root-owned files that block the next `rm -rf`.
docker run --rm -v "$work/repo":/repo -v "$keys":/keys:ro "$ALPINE_IMAGE" sh -c "
  trap 'chown -R $(id -u):$(id -g) /repo' EXIT
  set -e
  apk add -q --no-cache abuild >/dev/null
  for a in x86_64 aarch64; do
    cd /repo/\$a
    rm -f APKINDEX.tar.gz
    # Only packages whose version apk accepts go into the index (v0.1.0-beta.0/.1/.2 were built as _beta.N).
    set --
    for f in ctrsp-*.apk; do v=\${f#ctrsp-}; v=\${v%.apk}; if apk version -c \"\$v\" >/dev/null; then set -- \"\$@\" \"\$f\"; fi; done
    apk version -c $apkv >/dev/null || { echo \"new version $apkv is not a valid apk version\" >&2; exit 1; }
    apk index -q --allow-untrusted --rewrite-arch \$a -o APKINDEX.tar.gz \"\$@\"
    abuild-sign -q -k /keys/key.pem -p $KEY_NAME APKINDEX.tar.gz
  done
  cp /keys/$KEY_NAME /etc/apk/keys/
  for a in x86_64 aarch64; do apk verify /repo/\$a/*.apk; done
  # The signed index must be accepted with only the committed key: 'apk update' exits 0 even for an unsigned index,
  # but 'add --simulate' fails when the index is untrusted (tested 2026-11-19).
  apk --repositories-file /dev/null -X /repo add --simulate ctrsp | grep -F 'ctrsp ($pkgver)' >/dev/null || { echo 'apk would not pick $pkgver' >&2; exit 1; }"
cp "$pubkey" "$work/repo/$KEY_NAME"

if [[ "${DRY_RUN:-0}" == 1 ]]; then echo "DRY_RUN: repository in $work/repo, nothing uploaded"; exit 0; fi

for a in x86_64 aarch64; do
  aws s3 sync "$work/repo/$a/" "s3://$BUCKET/apk/$a/" --only-show-errors --exclude APKINDEX.tar.gz \
    --content-type application/octet-stream --cache-control "public, max-age=31536000, immutable"
done
aws s3 cp "$work/repo/$KEY_NAME" "s3://$BUCKET/apk/$KEY_NAME" --only-show-errors --content-type text/plain \
  --cache-control "public, max-age=300"
for a in x86_64 aarch64; do
  aws s3 cp "$work/repo/$a/APKINDEX.tar.gz" "s3://$BUCKET/apk/$a/APKINDEX.tar.gz" --only-show-errors \
    --cache-control "public, max-age=300"
done

dist="${DISTRIBUTION_ID:-$(aws cloudfront list-distributions \
  --query "DistributionList.Items[?contains(Aliases.Items, '${BASE_URL#https://}')].Id | [0]" --output text)}"
[[ -n "$dist" && "$dist" != None ]] || { echo "no CloudFront distribution for $BASE_URL" >&2; exit 1; }
aws cloudfront create-invalidation --distribution-id "$dist" --paths '/apk/*/APKINDEX.tar.gz' "/apk/$KEY_NAME" \
  --query Invalidation.Id --output text
echo "published $version to $BASE_URL/apk"
