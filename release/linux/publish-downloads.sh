#!/usr/bin/env bash
# Build ctrsp for linux and windows (amd64, arm64) and upload it with ctrsp-setup and ctrsp-setup.ps1 to the download
# host (D-075, D-100).
#
#   release/linux/publish-downloads.sh v0.0.1-test              # build, upload, set ctrsp/latest
#   NO_LATEST=1 release/linux/publish-downloads.sh v0.0.2       # upload without moving latest
#   NO_LATEST=0 release/linux/publish-downloads.sh v0.0.1-test  # pre-releases move latest only when asked
#   DRY_RUN=1  release/linux/publish-downloads.sh v0.0.1-test   # build into ./out/downloads only
#
# Layout in s3://$BUCKET: ctrsp-setup, ctrsp-setup.ps1, ctrsp/latest,
# ctrsp/<version>/{ctrsp-linux-amd64,ctrsp-linux-arm64,ctrsp-darwin-amd64,ctrsp-darwin-arm64,ctrsp-windows-amd64.exe,
# ctrsp-windows-arm64.exe,SHA256SUMS}.
# A version that is already uploaded with other bytes is refused (released files never change).
# Needs Go, the AWS CLI and credentials that may write the bucket and invalidate the distribution.
set -euo pipefail

version="${1:?usage: publish-downloads.sh vX.Y.Z}"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]+)?$ ]] || { echo "bad version: $version" >&2; exit 2; }
BUCKET="${BUCKET:?set BUCKET to the download bucket}"
BASE_URL="${BASE_URL:-https://get.beta.containersplice.org}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
out="$root/out/downloads/$version"
rm -rf "$out" && mkdir -p "$out"

# Publish only committed code; ALLOW_DIRTY=1 for a local DRY_RUN.
if [[ -n "$(git -C "$root" status --porcelain)" ]] && [[ "${ALLOW_DIRTY:-0}" != 1 ]]; then
  echo "refused: uncommitted or untracked files in $root" >&2; exit 1
fi
echo "publishing $version from commit $(git -C "$root" rev-parse HEAD)"
# Pre-releases (vX.Y.Z-...) do not move ctrsp/latest unless NO_LATEST=0 is given.
[[ "$version" == *-* ]] && NO_LATEST="${NO_LATEST:-1}"

# Reproducible build: same commit and Go version give the same bytes (-trimpath, no build ID, no VCS stamp).
files=()
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    f="ctrsp-$os-$arch"; [[ "$os" == windows ]] && f="$f.exe"
    (cd "$root" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false \
      -ldflags "-s -w -buildid= -X main.version=$version" -o "$out/$f" ./cmd/ctrsp)
    files+=("$f")
  done
done
(cd "$out" && sha256sum "${files[@]}" >SHA256SUMS)
cat "$out/SHA256SUMS"
# EXPECT_SUMS: sums from an independent build of the same commit (release workflow); any difference stops here.
if [[ -n "${EXPECT_SUMS:-}" ]]; then cmp "$out/SHA256SUMS" "$EXPECT_SUMS" || { echo "refused: build differs from $EXPECT_SUMS" >&2; exit 1; }; fi

if [[ "${DRY_RUN:-0}" == 1 ]]; then echo "DRY_RUN: built in $out, nothing uploaded"; exit 0; fi

# Refuse to move ctrsp/latest backwards before anything is uploaded. Note: sort -V orders v0.1.0 before v0.1.0-test,
# so publishing a pre-release with NO_LATEST=0 after its final release is not caught (rare, opt-in).
if [[ "${NO_LATEST:-0}" != 1 ]]; then
  cur="$(aws s3 cp "s3://$BUCKET/ctrsp/latest" - 2>/dev/null | tr -d ' \r\n' || true)"
  if [[ -n "$cur" && "$(printf '%s\n%s\n' "$cur" "$version" | sort -V | tail -n 1)" != "$version" ]]; then
    echo "refused: $version is older than ctrsp/latest ($cur); use NO_LATEST=1" >&2; exit 1
  fi
fi

prefix="s3://$BUCKET/ctrsp/$version"
if err="$(aws s3api head-object --bucket "$BUCKET" --key "ctrsp/$version/SHA256SUMS" 2>&1 >/dev/null)"; then
  aws s3 cp "$prefix/SHA256SUMS" "$out/SHA256SUMS.remote" --only-show-errors
  if cmp -s "$out/SHA256SUMS" "$out/SHA256SUMS.remote"; then
    echo "$version already uploaded with the same bytes; not uploading again"
  else
    echo "refused: $version is already uploaded with different bytes" >&2; exit 1
  fi
elif [[ "$err" != *"Not Found"* && "$err" != *404* ]]; then
  echo "cannot check s3://$BUCKET/ctrsp/$version: $err" >&2; exit 1
else
  immutable="public, max-age=31536000, immutable"
  # SHA256SUMS last, so a version is only "there" once its binaries are.
  for f in "${files[@]}"; do
    aws s3 cp "$out/$f" "$prefix/$f" --only-show-errors --content-type application/octet-stream --cache-control "$immutable"
  done
  aws s3 cp "$out/SHA256SUMS" "$prefix/SHA256SUMS" --only-show-errors --content-type text/plain --cache-control "$immutable"
fi
rm -f "$out/SHA256SUMS.remote"

short="public, max-age=300"
# The setup scripts name the beta host; a copy for another host names that host instead.
sed "s|https://get.beta.containersplice.org|$BASE_URL|g" "$root/release/linux/ctrsp-setup.sh" >"$out/ctrsp-setup"
sed "s|https://get.beta.containersplice.org|$BASE_URL|g" "$root/release/windows/ctrsp-setup.ps1" >"$out/ctrsp-setup.ps1"
aws s3 cp "$out/ctrsp-setup" "s3://$BUCKET/ctrsp-setup" --only-show-errors \
  --content-type "text/x-shellscript; charset=utf-8" --cache-control "$short"
aws s3 cp "$out/ctrsp-setup.ps1" "s3://$BUCKET/ctrsp-setup.ps1" --only-show-errors \
  --content-type "text/plain; charset=utf-8" --cache-control "$short"
paths=(/ctrsp-setup /ctrsp-setup.ps1)
if [[ "${NO_LATEST:-0}" != 1 ]]; then
  printf '%s\n' "$version" | aws s3 cp - "s3://$BUCKET/ctrsp/latest" --only-show-errors \
    --content-type text/plain --cache-control "$short"
  paths+=(/ctrsp/latest)
fi

dist="${DISTRIBUTION_ID:-$(aws cloudfront list-distributions \
  --query "DistributionList.Items[?contains(Aliases.Items, '${BASE_URL#https://}')].Id | [0]" --output text)}"
[[ -n "$dist" && "$dist" != None ]] || { echo "no CloudFront distribution for $BASE_URL" >&2; exit 1; }
aws cloudfront create-invalidation --distribution-id "$dist" --paths "${paths[@]}" --query Invalidation.Id --output text
echo "published $version: curl -fsSL $BASE_URL/ctrsp-setup | sh"
echo "  Windows: irm $BASE_URL/ctrsp-setup.ps1 | iex"
