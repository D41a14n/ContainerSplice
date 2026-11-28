#!/usr/bin/env bash
# Feature gate (docs/FEATURE-GATE.md): conformance + speed for every testdata/features/<id>/ fixture, docker vs ctrsp.
# Runs on the Linux benchmark host (needs docker + buildx, crane, python3, registry:2 on localhost:5000 from bench/setup.sh,
# and `ctrsp` on PATH or CTRSP=/path/to/ctrsp).
# Usage: bench/features/run-gate.sh [-n N] [-l NLARGE] [-f "feat1 feat2"] [-o OUTDIR] [-X same|cross] [-S] [-C]
#   -n N       iterations per tool for size class small (default 10)
#   -l N       iterations for size class large (default 5)
#   -f LIST    only these features (default: all directories under testdata/features/ that hold a Dockerfile)
#   -o DIR     results directory (default bench/features/results/<UTC date>[-<n>])
#   -X SCN     same (default): base and target in registry X (localhost:5000); cross: base in X, target in registry Y (localhost:5001), so ctrsp cannot use
#              a same-registry mount and Docker also pushes to Y. The cross scenario writes speed-cross/ and GATE-cross.md; use -C to skip conformance there.
#   -S / -C    skip speed / skip conformance
# Results: <OUTDIR>/{environment.txt,bases.env,GATE.md,conformance/<f>.{json,txt},speed/<f>.tsv,logs/}
# Env: BENCH_UPLOAD_HOOK=<script> is called with OUTDIR after every feature (partial results survive a timeout).
#      GATE_NOINSPECT=1 adds the control series `ctrsp-noinspect` (ctrsp build --no-inspect-base): timed like the others, never part of a
#      verdict and ignored by report.py. Since D-048 the default inspects registry bases, so `ctrsp` and `ctrsp-inspect` are the same build;
#      this series shows what the inspection costs.
#      GATE_COLDINDEX=1 adds the control series `ctrsp-coldindex` (D-052): the default build with an EMPTY base-layer index (fresh
#      CTRSP_CACHE_DIR per run), i.e. the first build on a machine. `ctrsp` and `ctrsp-inspect` keep the index of the instance, so after
#      the warm-up pass they are warm-index builds. Never part of a verdict and ignored by report.py until FEATURE-GATE.md says otherwise.
set -uo pipefail
umask 022   # fixture contexts must not depend on the caller's umask (gate run of 2026-11-12 inherited 077)
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
FEAT="$REPO/testdata/features"
export PATH="$PATH:/usr/local/go/bin"
DEFAULT_CONF="${DEFAULT_CONF:-all}"   # fixtures that also get a default-mode (no --inspect-base) conformance run; "all" = every fixture
N=10; NLARGE=5; ONLY=""; OUT=""; DO_SPEED=1; DO_CONF=1; SCN=same
while getopts "n:l:f:o:X:SC" o; do
  case "$o" in n) N="$OPTARG" ;; l) NLARGE="$OPTARG" ;; f) ONLY="$OPTARG" ;; o) OUT="$OPTARG" ;; X) SCN="$OPTARG" ;; S) DO_SPEED=0 ;; C) DO_CONF=0 ;; *) exit 2 ;; esac
done
case "$SCN" in same) SPEEDDIR=speed; GATEFILE=GATE.md; TGT_PORT=5000 ;; cross) SPEEDDIR=speed-cross; GATEFILE=GATE-cross.md; TGT_PORT=5001 ;; *) echo "-X must be same or cross" >&2; exit 2 ;; esac
# The ctrsp binary: CTRSP, else the one on PATH.
CTRSP_BIN="${CTRSP:-$(command -v ctrsp || true)}"
[ -x "$CTRSP_BIN" ] || { echo "ctrsp not found (put it on PATH or set CTRSP)" >&2; exit 1; }
for t in docker crane python3 shuf awk sed curl; do command -v "$t" >/dev/null || { echo "missing tool: $t" >&2; exit 1; }; done
SUDO=""; [ "$(id -u)" -eq 0 ] || SUDO="sudo"
# docker-cold empties the BuildKit cache and removes the images this harness created or pulled. Refuse to run on a host that runs
# other containers (this is meant for the dedicated benchmark instance); GATE_DEDICATED_HOST=1 overrides the check.
others="$(docker ps --format '{{.Names}}' | grep -vxE 'bench-registry|bench-registry-y' || true)"
if [ -n "$others" ] && [ "${GATE_DEDICATED_HOST:-0}" != 1 ]; then
  echo "refusing: containers other than bench-registry are running ($others); the gate wipes the BuildKit cache. Set GATE_DEDICATED_HOST=1 to override." >&2; exit 1
fi

if [ -z "$OUT" ]; then
  OUT="$HERE/results/$(date -u +%Y-%m-%d)"
  i=1; base="$OUT"; while [ -e "$OUT" ]; do i=$((i + 1)); OUT="$base-$i"; done
fi
mkdir -p "$OUT/conformance" "$OUT/conformance-default" "$OUT/$SPEEDDIR" "$OUT/logs"
WORK="$(mktemp -d)"; trap 'rm -rf "$WORK"' EXIT
export CTRSP_CACHE_DIR="${CTRSP_CACHE_DIR:-$WORK/ctrsp-cache}"   # base-layer index of the ctrsp and ctrsp-inspect series (D-052): explicit, never the caller's HOME
hook() { [ -z "${BENCH_UPLOAD_HOOK:-}" ] || "$BENCH_UPLOAD_HOOK" "$OUT" || true; }

# ---------- environment record ----------
imds() { local t; t="$(curl -fsS -m 2 -X PUT http://169.254.169.254/latest/api/token -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' 2>/dev/null)" || return 0
  curl -fsS -m 2 -H "X-aws-ec2-metadata-token: $t" "http://169.254.169.254/latest/meta-data/$1" 2>/dev/null || true; }
build_info="$REPO/BUILD_INFO"
{
  echo "timestamp_utc=$(date -u +%Y%m%dT%H%M%SZ)"
  echo "host=$(hostname)"
  echo "instance_type=$(imds instance-type)"
  echo "kernel=$(uname -r)"
  echo "os=$(. /etc/os-release && echo "$PRETTY_NAME")"
  echo "cpu=$(lscpu | sed -n 's/^Model name:[[:space:]]*//p')"
  echo "vcpus=$(nproc)"
  echo "mem_kb=$(awk '/MemTotal/{print $2}' /proc/meminfo)"
  echo "docker=$(docker version --format '{{.Server.Version}}' 2>/dev/null)"
  echo "docker_storage=$(docker info --format '{{.DriverStatus}}' 2>/dev/null | head -c 200)"
  echo "buildx=$(docker buildx version 2>/dev/null)"
  echo "crane=$(crane version 2>/dev/null)"
  echo "python=$(python3 --version 2>&1)"
  echo "go=$(go version 2>/dev/null || echo none)"
  echo "ctrsp_path=$CTRSP_BIN"
  echo "ctrsp_sha256=$(sha256sum "$CTRSP_BIN" | cut -d' ' -f1)"
  if [ -f "$build_info" ]; then
    echo "ctrsp_git_sha=$(head -1 "$build_info")"
    echo "bundle_dirty=$(tail -n +2 "$build_info" | tr '\n' ' ')"
  else
    echo "ctrsp_git_sha=$(git -C "$REPO" rev-parse HEAD 2>/dev/null || echo unknown)"
    echo "bundle_dirty=$(git -C "$REPO" status --porcelain 2>/dev/null | head -20 | tr '\n' ' ')"
  fi
  echo "scenario=$SCN"
  echo "iterations_small=$N"
  echo "iterations_large=$NLARGE"
  echo "registry=$(docker exec bench-registry registry --version 2>&1 | head -1)"
  echo "registry_y=$(docker exec bench-registry-y registry --version 2>&1 | head -1)"
  echo "control_noinspect=${GATE_NOINSPECT:-0} (1: extra series ctrsp-noinspect = ctrsp build --no-inspect-base, not in any verdict; since D-048 ctrsp and ctrsp-inspect are the same build)"
  echo "control_coldindex=${GATE_COLDINDEX:-0} (1: extra series ctrsp-coldindex = default build with an empty base-layer index, not in any verdict; ctrsp and ctrsp-inspect use the run's own index directory, see ctrsp_cache_dir: empty at the start, so each feature is warm after its warm-up pass, D-052)"
  echo "ctrsp_cache_dir=$CTRSP_CACHE_DIR (empty at the start of the run unless the caller set it)"
  echo "method=4 tools (ctrsp default, ctrsp --inspect-base, docker-cold, docker-nocache; plus the ctrsp-noinspect control when control_noinspect=1, the ctrsp-coldindex control when control_coldindex=1, plus crane where applicable) per iteration in random order (shuf), 1 discarded warm-up pass per feature, page cache dropped before every timed run, destination repo wiped before every run"
} > "$OUT/environment.txt"
cp "$FEAT/BASES" "$OUT/BASES"

curl -fsS http://localhost:5000/v2/ >/dev/null || { echo "registry:2 not reachable on localhost:5000 (run bench/setup.sh)" >&2; exit 1; }
# the registry must really take an upload after the wipe (descriptor cache disabled by bench/setup.sh); fail the whole run otherwise
bash "$REPO/bench/tools/selfcheck-upload.sh" | tee "$OUT/selfcheck.txt" || { echo "self-check failed: speed numbers would not include the layer upload" >&2; exit 1; }
if [ "$SCN" = cross ]; then
  curl -fsS http://localhost:5001/v2/ >/dev/null || { echo "registry Y not reachable on localhost:5001 (run bench/setup.sh)" >&2; exit 1; }
  bash "$REPO/bench/tools/selfcheck-upload.sh" bench-registry-y 5001 | tee "$OUT/selfcheck-y.txt" || { echo "self-check of registry Y failed" >&2; exit 1; }
fi
RUN_NONCE="$(date +%s)-$$"
expect_refusal() { grep -q '^Expect: ctrsp-build-error' "$FEAT/$1/FEATURE.md" 2>/dev/null; }   # fixtures where ctrsp must refuse (KD-004): conformance only, no timing

# base without PATH (KD-009 fixture): an image whose config has no Env, built with crane (no base, one tiny layer) and platform set
nb="$WORK/nopath"; mkdir -p "$nb"; echo nopath > "$nb/f"; touch -d '2026-01-01T00:00:00Z' "$nb/f"
tar -C "$nb" --sort=name --mtime='2026-01-01 00:00:00Z' --owner=0 --group=0 --numeric-owner -cf "$nb/layer.tar" f
if crane append --insecure -f "$nb/layer.tar" -t localhost:5000/mirror/nopath:1 >/dev/null 2>"$OUT/logs/nopath.log" \
   && crane mutate --insecure --set-platform linux/amd64 -t localhost:5000/mirror/nopath:1 localhost:5000/mirror/nopath:1 >>"$OUT/logs/nopath.log" 2>&1; then
  echo "nopath_base=$(crane digest localhost:5000/mirror/nopath:1)" >> "$OUT/environment.txt"
else
  echo "WARNING: could not build the no-PATH base (see logs/nopath.log); the KD-009 fixture will report an error" >&2
fi
rm -rf "$nb"

# ---------- mirror the pinned bases into the local registry (digest preserved) ----------
SED_ARGS=(); : > "$OUT/bases.env"
while IFS= read -r line; do
  line="${line%%#*}"; line="$(echo "$line" | tr -d '[:space:]')"
  [ -n "$line" ] || continue
  ref="${line%@*}"; dig="${line#*@}"; name="${ref%%:*}-${ref#*:}"
  crane copy "${ref%%:*}@$dig" "localhost:5000/mirror/$name:pinned" >/dev/null || { echo "mirror failed for $line" >&2; exit 1; }
  got="$(crane digest "localhost:5000/mirror/$name:pinned")"
  [ "$got" = "$dig" ] || { echo "mirrored digest $got != pinned $dig for $ref" >&2; exit 1; }
  mirrored="localhost:5000/mirror/$name@$dig"
  echo "$ref=$mirrored" >> "$OUT/bases.env"
  esc="$(printf '%s' "$ref" | sed 's/[.[\*^$/]/\\&/g')"
  SED_ARGS+=(-e "s#^\\(FROM[[:space:]]\\+\\(--[^[:space:]]*[[:space:]]\\+\\)*\\)$esc@$dig#\\1$mirrored#")
  SED_ARGS+=(-e "s#--from=$esc@$dig#--from=$mirrored#g")   # COPY --from=<image> (D-090)
done < "$FEAT/BASES"

# ---------- per-feature work dirs ----------
prep_feature() { # $1 = id -> $WORK/<id>/{Dockerfile,ctx}
  local f="$1" w="$WORK/$1"
  rm -rf "$w"; mkdir -p "$w/ctx"
  [ ! -d "$FEAT/$f/ctx" ] || cp -a "$FEAT/$f/ctx/." "$w/ctx/"
  # normalise BEFORE gen.sh/modes.txt (a gen.sh may set odd modes on purpose, e.g. copy-preserve-mode; gate run 3 harness fix)
  find "$w/ctx" -type d -exec chmod 0755 {} +
  find "$w/ctx" -type f -exec chmod 0644 {} +
  if [ -f "$FEAT/$f/gen.sh" ]; then CTX="$w/ctx" bash "$FEAT/$f/gen.sh" > "$OUT/logs/$f.gen.log" 2>&1 || { echo "gen.sh failed for $f" >&2; return 1; }; fi
  if [ -f "$FEAT/$f/modes.txt" ]; then
    while read -r m p; do [ -z "$m" ] || chmod "$m" "$w/ctx/$p"; done < "$FEAT/$f/modes.txt"
  fi
  find "$w/ctx" -exec touch -h -d '2026-01-01T00:00:00Z' {} +
  sed "${SED_ARGS[@]}" "$FEAT/$f/Dockerfile" > "$w/Dockerfile"
  if grep -qiE '^FROM[[:space:]]+(--[^[:space:]]+[[:space:]]+)*[a-z]' "$FEAT/$f/Dockerfile" && ! grep -qiE '^FROM[[:space:]]+scratch' "$FEAT/$f/Dockerfile"; then
    grep -q 'localhost:5000/mirror' "$w/Dockerfile" || { echo "FROM rewrite did not apply for $f" >&2; return 1; }
  fi
}

# ---------- conformance ----------
conformance() { # $1 = id
  local f="$1" w="$WORK/$1" raw="$WORK/$1/raw" log="$OUT/logs/$1.conf.log"
  rm -rf "$raw"; mkdir -p "$raw"
  local bx=(docker buildx build --provenance=false --sbom=false --platform linux/amd64 -f "$w/Dockerfile" --output "type=oci,dest=$raw/docker.tar" "$w/ctx")
  if ! "${bx[@]}" > "$log" 2>&1; then
    echo "default buildx builder cannot export OCI; falling back to a docker-container builder (network=host)" >> "$log"
    docker buildx inspect gate-oci >/dev/null 2>&1 || docker buildx create --name gate-oci --driver docker-container --driver-opt network=host >> "$log" 2>&1
    docker buildx build --builder gate-oci --provenance=false --sbom=false --platform linux/amd64 -f "$w/Dockerfile" --output "type=oci,dest=$raw/docker.tar" "$w/ctx" >> "$log" 2>&1 \
      || { echo '{"status":"ERROR","diffs":[],"info":{},"error":"docker buildx build failed, see logs"}' > "$OUT/conformance/$f.json"; echo "ERROR docker build failed" > "$OUT/conformance/$f.txt"; return 0; }
  fi
  if expect_refusal "$f"; then   # FEATURE.md declares `Expect: ctrsp-build-error`: Docker builds, ctrsp must refuse
    if "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --layout "$raw/ctrsp" --insecure --inspect-base >> "$log" 2>&1; then
      echo '{"status":"FAIL","diffs":[{"key":"expected-refusal","docker":"built","ctrsp":"built","known":null}],"info":{},"error":"FEATURE.md declares that ctrsp refuses this build, but it built"}' > "$OUT/conformance/$f.json"
      echo "FAIL expected refusal but ctrsp built" > "$OUT/conformance/$f.txt"
    else
      python3 - "$OUT/conformance/$f.json" "$log" <<'PY'
import json, sys
tail = open(sys.argv[2], encoding="utf-8", errors="replace").read().strip().splitlines()[-2:]
json.dump({"status": "REFUSED", "diffs": [], "info": {}, "error": "ctrsp refused as declared: " + " | ".join(tail)}, open(sys.argv[1], "w"))
PY
      echo "REFUSED (as declared in FEATURE.md)" > "$OUT/conformance/$f.txt"
    fi
    head -1 "$OUT/conformance/$f.txt"; rm -rf "$raw"; return 0
  fi
  if ! "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --layout "$raw/ctrsp" --insecure --inspect-base >> "$log" 2>&1; then
    python3 - "$OUT/conformance/$f.json" "$log" <<'PY'
import json, sys
tail = open(sys.argv[2], encoding="utf-8", errors="replace").read().strip().splitlines()[-3:]
json.dump({"status": "ERROR", "diffs": [], "info": {}, "error": "ctrsp build failed: " + " | ".join(tail)}, open(sys.argv[1], "w"))
PY
    echo "ERROR ctrsp build failed (see logs/$f.conf.log)" > "$OUT/conformance/$f.txt"; return 0
  fi
  python3 "$HERE/conformance.py" "$raw/docker.tar" "$raw/ctrsp" --known "$FEAT/$f/FEATURE.md" --json "$OUT/conformance/$f.json" > "$OUT/conformance/$f.txt" 2>&1
  head -1 "$OUT/conformance/$f.txt"
  # default-mode conformance (D-025): ctrsp WITHOUT --inspect-base, for the registry fixtures in DEFAULT_CONF; only
  # `KNOWN-DEFAULT:` lines of the FEATURE.md apply, anything else is a FAIL
  case " $DEFAULT_CONF " in *" all "*|*" $f "*)
    rm -rf "$raw/ctrsp-default"
    if "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --layout "$raw/ctrsp-default" --insecure --quiet >> "$log" 2>&1; then
      python3 "$HERE/conformance.py" "$raw/docker.tar" "$raw/ctrsp-default" --mode default --known "$FEAT/$f/FEATURE.md" --json "$OUT/conformance-default/$f.json" > "$OUT/conformance-default/$f.txt" 2>&1
      echo "default mode: $(head -1 "$OUT/conformance-default/$f.txt")"
    else
      echo '{"status":"ERROR","diffs":[],"info":{},"error":"ctrsp default-mode build failed, see logs"}' > "$OUT/conformance-default/$f.json"
    fi ;;
  esac
  rm -rf "$raw"
}

# ---------- speed ----------
now() { date +%s.%N; }
wipe_registry() { $SUDO docker exec bench-registry rm -rf /var/lib/registry/docker/registry/v2/repositories/gate
  [ "$SCN" != cross ] || $SUDO docker exec bench-registry-y rm -rf /var/lib/registry/docker/registry/v2/repositories/gate; }
# bytes the registry container received from clients (uploads) and sent to clients (downloads): its own eth0 counters. The loopback counter cannot tell direction (rx == tx there).
regstat() { $SUDO docker exec "$1" sh -c 'cat /sys/class/net/eth0/statistics/rx_bytes /sys/class/net/eth0/statistics/tx_bytes' | tr '\n' ' '; }
reglines() { $SUDO docker logs "$1" 2>&1 | wc -l; }
regreqs() { $SUDO docker logs "$1" 2>&1 | tail -n +$(($2 + 1)) | python3 "$HERE/regcount.py"; }
drop_caches() { sync; echo 3 | $SUDO tee /proc/sys/vm/drop_caches >/dev/null; }
run_tool() { # $1 id $2 tool -> prints "<seconds> <exit> <lo_tx> <xin> <xout> <yin> <yout> <reqs_x> <reqs_y>"
  # every timed run pushes to its own repository (nonce + nanosecond timestamp; run_tool runs in a subshell, so no counter): independent of the wipe and of any registry cache
  local f="$1" tool="$2" w="$WORK/$1" dest="localhost:$TGT_PORT/gate/$1-$2-$RUN_NONCE-$(date +%s%N):latest" s e rc b0 b1 x0 x1 y0 y1 lx ly reqx reqy="-"
  case "$tool" in
    docker-cold)
      docker buildx prune -af >/dev/null 2>&1 || true
      # only what the harness created: its push-target images and the mirrored bases (no `docker system prune`)
      docker image rm -f $(docker image ls --format '{{.ID}} {{.Repository}}' | awk 'index($2,"localhost:5000/gate/")==1 || index($2,"localhost:5001/gate/")==1 || index($2,"localhost:5000/mirror/")==1 {print $1}' | sort -u) >/dev/null 2>&1 || true
      docker image rm -f $(docker image ls --filter dangling=true -q) >/dev/null 2>&1 || true ;;
    docker-nocache)
      docker pull -q "$(awk 'toupper($1)=="FROM"{for(i=2;i<=NF;i++) if($i !~ /^--/){print $i; exit}}' "$w/Dockerfile")" >/dev/null 2>&1 || true ;;
  esac
  wipe_registry; drop_caches   # disk hygiene (the wipe is not what makes the upload happen any more)
  x0="$(regstat bench-registry)"; lx="$(reglines bench-registry)"; y0="0 0"
  [ "$SCN" != cross ] || { y0="$(regstat bench-registry-y)"; ly="$(reglines bench-registry-y)"; }
  [ "$tool" != ctrsp-coldindex ] || rm -rf "$WORK/$1/coldindex"   # untimed: this series always starts without a base-layer index
  b0="$(cat /sys/class/net/lo/statistics/tx_bytes)"; s="$(now)"
  case "$tool" in
    crane)          local cs cd base lt="$WORK/$1/crane-layer.tar"   # CONTROL (never in a verdict): tar the source and append it with crane; tar creation is inside the timing
                    read -r cs cd < "$FEAT/$1/crane.txt"
                    base="$(awk 'toupper($1)=="FROM"{for(i=2;i<=NF;i++) if($i !~ /^--/){print $i; exit}}' "$w/Dockerfile")"
                    { tar -C "$w/ctx/$cs" --sort=name --mtime='2026-01-01 00:00:00Z' --owner=0 --group=0 --numeric-owner --transform "s,^\./,${cd#/}/," -cf "$lt" . \
                      && crane append --insecure -b "$base" -f "$lt" -t "$dest" ; } >/dev/null 2>&1 ;;
    docker-cold)    docker buildx build --provenance=false --sbom=false --platform linux/amd64 -f "$w/Dockerfile" --output "type=image,name=$dest,push=true,registry.insecure=true" "$w/ctx" >/dev/null 2>&1 ;;
    docker-nocache) docker buildx build --no-cache --provenance=false --sbom=false --platform linux/amd64 -f "$w/Dockerfile" --output "type=image,name=$dest,push=true,registry.insecure=true" "$w/ctx" >/dev/null 2>&1 ;;
    ctrsp)          "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --push="$dest" --insecure --quiet >/dev/null 2>&1 ;;
    ctrsp-inspect)  "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --push="$dest" --insecure --inspect-base >/dev/null 2>&1 ;;
    ctrsp-noinspect) "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --push="$dest" --insecure --no-inspect-base --quiet >/dev/null 2>&1 ;;
    ctrsp-coldindex) CTRSP_CACHE_DIR="$WORK/$1/coldindex" "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --push="$dest" --insecure --quiet >/dev/null 2>&1 ;;
  esac
  rc=$?; e="$(now)"; b1="$(cat /sys/class/net/lo/statistics/tx_bytes)"
  x1="$(regstat bench-registry)"; y1="0 0"; sleep 0.3   # untimed: let the registry flush its access log
  reqx="$(regreqs bench-registry "$lx" | tr -d ' ')"; reqx="${reqx:--}"
  if [ "$SCN" = cross ]; then y1="$(regstat bench-registry-y)"; reqy="$(regreqs bench-registry-y "$ly" | tr -d ' ')"; reqy="${reqy:--}"; fi
  # per-row sanity check: a build that reports success must have PUT at least one manifest to the target registry; otherwise the request log
  # was not captured (or nothing was pushed) and the row is marked INVALID by turning its exit code into 97 (counted as a failed timed run in GATE.md)
  if [ "$rc" = 0 ]; then
    local tgt="$reqx"; [ "$SCN" != cross ] || tgt="$reqy"
    case "$tgt" in *man_put=[1-9]*) ;; *) echo "INVALID row: $f $tool rc=0 but no manifest PUT in the target registry log ($tgt)" >&2; rc=97 ;; esac
  fi
  awk -v s="$s" -v e="$e" -v rc="$rc" -v b="$((b1 - b0))" -v x0="$x0" -v x1="$x1" -v y0="$y0" -v y1="$y1" -v rx="$reqx" -v ry="$reqy" 'BEGIN{
    split(x0, a, " "); split(x1, b2, " "); split(y0, c, " "); split(y1, d, " ");
    printf "%.4f %d %d %d %d %d %d %s %s\n", e - s, rc, b, b2[1] - a[1], b2[2] - a[2], d[1] - c[1], d[2] - c[2], rx, ry}'
}
speed() { # $1 id $2 n $3 pass(main|rerun)
  local f="$1" n="$2" pass="$3" tsv="$OUT/$SPEEDDIR/$1.tsv" i pos t r tools="ctrsp ctrsp-inspect docker-cold docker-nocache"
  [ ! -f "$FEAT/$f/crane.txt" ] || tools="$tools crane"   # crane control only where a COPY equivalent is declared
  [ "${GATE_NOINSPECT:-0}" != 1 ] || tools="$tools ctrsp-noinspect"   # control (D-048): the opt-out, never in a verdict
  [ "${GATE_COLDINDEX:-0}" != 1 ] || tools="$tools ctrsp-coldindex"   # control (D-052): first build on a machine, never in a verdict
  for t in $tools; do   # discarded warm-up pass: logged, and a failure is called out
    read -r sec rc lob _ <<< "$(run_tool "$f" "$t")"; echo "$f warmup $t ${sec}s exit=$rc lo_tx_bytes=$lob" >> "$OUT/logs/warmup.log"
    [ "$rc" = 0 ] || echo "WARNING: warm-up $t failed for $f (exit $rc); timed runs will probably fail too" >&2
  done
  for i in $(seq 1 "$n"); do
    pos=0
    for t in $(printf '%s\n' $tools | shuf); do
      pos=$((pos + 1)); read -r sec rc lob xin xout yin yout reqx reqy <<< "$(run_tool "$f" "$t")"
      # cols 7-13: loopback tx bytes, base registry X in/out, target registry Y in/out (0 unless cross), request counts X and Y
      printf '%s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$pass" "$i" "$pos" "$t" "$sec" "$rc" "$lob" "$xin" "$xout" "$yin" "$yout" "$reqx" "$reqy" >> "$tsv"
    done
  done
}

feats=()
for d in "$FEAT"/*/; do
  id="$(basename "$d")"; [ -f "$d/Dockerfile" ] || continue
  if [ -n "$ONLY" ]; then case " $ONLY " in *" $id "*) ;; *) continue ;; esac; fi
  feats+=("$id")
done
[ "${#feats[@]}" -gt 0 ] || { echo "no fixtures selected" >&2; exit 1; }
echo "gate: ${#feats[@]} feature(s): ${feats[*]}  -> $OUT"

# pushed == built check (QA audit): push the feature with ctrsp, build it again with --layout, compare the digest ctrsp printed, the
# digest the registry serves and the layout's index digest; then pull the pushed image back with docker (it must be pullable)
PULLBACK="${PULLBACK:-all}"   # pushed == layout for every fixture (gate run 3); PULLBACK="a b" limits it
pullback() { # $1 id
  local f="$1" w="$WORK/$1" dest="localhost:$TGT_PORT/gate/$1-pullback-$RUN_NONCE:latest" printed served layout pulled="no"
  wipe_registry
  printed="$("$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --push="$dest" --insecure --inspect-base 2>>"$OUT/logs/pullback.log")"
  served="$(crane digest "$dest" 2>>"$OUT/logs/pullback.log")"
  rm -rf "$w/pb"; "$CTRSP_BIN" build -f "$w/Dockerfile" -C "$w/ctx" --layout "$w/pb" --insecure --inspect-base >/dev/null 2>>"$OUT/logs/pullback.log"
  layout="sha256:$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["manifests"][0]["digest"].split(":")[1])' "$w/pb/index.json")"
  docker image rm -f "$dest@$served" >/dev/null 2>&1 || true
  docker pull -q "$dest@$served" >/dev/null 2>>"$OUT/logs/pullback.log" && pulled="yes"
  # content comparison: pull the pushed image back as an OCI layout and compare diffIDs, config and manifest with the --layout build
  rm -rf "$w/pushed"; local cmp="cmp=unavailable"
  crane pull --format oci "$dest@$served" "$w/pushed" >/dev/null 2>>"$OUT/logs/pullback.log" \
    && cmp="$(python3 "$HERE/pullback.py" "$w/pushed" "$w/pb" 2>>"$OUT/logs/pullback.log")"
  local scratch=no; grep -qiE '^FROM[[:space:]]+scratch' "$FEAT/$f/Dockerfile" && scratch=yes
  echo "$f printed=$printed served=$served layout=$layout pulled_with_docker=$pulled scratch=$scratch $cmp" >> "$OUT/pullback.txt"
  # strict (printed == served == layout manifest digest) for non-scratch fixtures; for scratch fixtures diffIDs + config equality is enough and
  # a differing manifest digest is informational (push format vs forced-OCI layout)
  if [ "$pulled" = yes ] && [ "$printed" = "$served" ] && [ "$served" = "$layout" ]; then echo "$f pullback OK (strict)"
  elif [ "$pulled" = yes ] && [ "$printed" = "$served" ] && [ "$scratch" = yes ] && [ "$cmp" = "diffids=eq config=eq manifest=diff" ]; then echo "$f pullback OK (equivalent; manifest digest differs by format: informational)"
  else echo "$f pullback MISMATCH (see pullback.txt)"; fi
}

size_of() { awk 'tolower($0) ~ /^size class:/{print $3; exit}' "$FEAT/$1/FEATURE.md" 2>/dev/null; }
for f in "${feats[@]}"; do
  echo "=== $f"
  prep_feature "$f" || { echo "prep failed: $f" >&2; continue; }
  [ "$DO_CONF" = 1 ] && conformance "$f"
  if [ "$DO_SPEED" = 1 ] && ! expect_refusal "$f"; then
    n="$N"; [ "$(size_of "$f")" = large ] && n="$NLARGE"
    speed "$f" "$n" main
  fi
  if [ "$DO_SPEED" = 1 ] && ! expect_refusal "$f"; then case " $PULLBACK " in *" all "*|*" $f "*) pullback "$f" ;; esac; fi
  hook
done

# noise rule (FEATURE-GATE.md 3.4): SLOWER with overlapping ranges is re-run once with n=10
if [ "$DO_SPEED" = 1 ]; then
  for f in $(python3 "$HERE/report.py" --rerun-list "$OUT" --speed "$SPEEDDIR"); do
    expect_refusal "$f" && continue   # declared refusal fixtures are never timed (gate run 6: they were re-run by mistake)
    echo "=== rerun $f (n=10)"
    prep_feature "$f" && speed "$f" 10 rerun
    hook
  done
fi
python3 "$HERE/report.py" "$OUT" "$FEAT" --speed "$SPEEDDIR" --out "$GATEFILE" > "$OUT/logs/report.log" 2>&1 || cat "$OUT/logs/report.log"
cat "$OUT/$GATEFILE"
hook
echo "GATE_DONE $OUT"
