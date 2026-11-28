# Feature gate harness


Implements docs/FEATURE-GATE.md (D-017): for every fixture in `testdata/features/<id>/` check that `ctrsp build` produces the same image
as `docker buildx build` (conformance) and is not slower (speed). Runs on the Linux benchmark host (needs Docker, crane, python3, Go for
building ctrsp). The team runs it on a fresh AWS instance through private launch scripts that ship a `git archive` of HEAD;
the instance builds `ctrsp` with `go build ./cmd/ctrsp` and runs `run-gate.sh`.

```
bench/setup.sh                       # once per host (BENCH_SETUP_BASES="" skips the old s1-s4 base mirroring); starts registry:2 on localhost:5000
bench/features/run-gate.sh           # all fixtures, n=10 (5 for size class large), results in bench/features/results/<date>/
bench/features/run-gate.sh -f "copy-file copy-dir" -n 5   # subset
```
Files: `run-gate.sh` (driver), `conformance.py` (comparator, stdlib only), `report.py` (writes GATE.md; also the rerun list).

## Fixture convention
`testdata/features/<id>/{Dockerfile, ctx/, gen.sh?, modes.txt?, FEATURE.md}` and `testdata/features/BASES` (pinned `tag@digest`).
- `Dockerfile` has `FROM alpine:3.20@sha256:...`; the harness mirrors each BASES entry into `localhost:5000/mirror/` (same digest, asserted) and
  rewrites the FROM line on a temp copy, so Docker Hub is out of the picture and both tools build from the same registry bytes.
- `ctx/` is copied to a work dir (dirs 0755, files 0644, mtime fixed), then `gen.sh` runs with `CTX=<work ctx>` (symlinks, empty dirs, large
  trees that git cannot hold), then `modes.txt` (`<octal> <path relative to ctx>`) is applied.
- `FEATURE.md`: covered instructions, `Size class: small|large`, known differences, and machine-read lines `KNOWN: <fnmatch> -- <reason>`.

## Conformance
Docker: `docker buildx build --provenance=false --sbom=false --platform linux/amd64 --output type=oci,dest=x.tar` (falls back to a
`docker-container` builder with host networking if the default builder cannot export OCI). ctrsp: `ctrsp build --layout DIR --insecure`.
`conformance.py` normalises creation time, history, media types, compression, tar mtimes and attestation manifests, then compares:
image config (Env, User, WorkingDir, Entrypoint, Cmd, Labels, ExposedPorts, Volumes, StopSignal, Healthcheck, Shell, OnBuild, arch, os)
and the layers added on top of the shared base: flattened per path, type/mode/uid/gid/size/sha256/symlink target. Layer counts are
reported but are not a failure. A difference not matched by a `KNOWN:` pattern is **FAIL**; matched ones are shown as "PASS (n known)".
Difference keys: `config.<Field>`, `fs.only-docker:<path>`, `fs.only-ctrsp:<path>`, `fs.diff:<path>:<type|mode|uid|gid|size|sha256|link>`.
Limit: zstd layers are reported as ERROR (stdlib has no zstd); Docker's default is gzip.

## Speed
Per feature: one discarded warm-up pass, then n iterations; in each iteration the three tools run in **random order** (`shuf`, position is
recorded). Timed: build plus push to `localhost:5000/gate/...`; before every timed run the destination repo is wiped and the page cache dropped.
- `docker-cold`: Docker image store and BuildKit cache emptied before the run (base pulled and unpacked inside the timing).
- `docker-nocache`: base present locally, `--no-cache`.
- `ctrsp`: `ctrsp build --push=REF --insecure`, no local state.
Verdict (docs/FEATURE-GATE.md 3.4, D-019; D-018's earlier reading is superseded): FASTER = ctrsp's slowest iteration below the fastest iteration of
both Docker baselines; PARITY = ctrsp median below both Docker medians but ranges overlap; NOISE-ZONE = ctrsp median above either Docker median by
<= 10%; SLOWER = above either median by > 10%, or still above after the re-run (second review required). Every PARITY, NOISE-ZONE and SLOWER row is
re-run once at n=10 (pass `rerun`; the verdict comes from the re-run, the main-pass verdict is shown too; both stay in `speed/<id>.tsv`).
GATE.md also shows the number of failed timed runs per row (excluded from the statistics, never silent); warm-up results go to `logs/warmup.log`.
Registry state (after bench/probes/registry-wipe): bench/setup.sh starts the registry with the blob descriptor cache disabled (`REGISTRY_STORAGE_CACHE_BLOBDESCRIPTOR=`),
every timed run pushes to its own repository (`gate/<id>-<tool>-<nonce>-<ns>`), the wipe is disk hygiene only, and `bench/tools/selfcheck-upload.sh` aborts the whole run unless a
5 MB layer pushed twice to the same repository with the wipe in between is uploaded both times (`selfcheck.txt`). Column 7 of `speed/<id>.tsv` and the GATE.md column
"loopback MB per run" record the loopback bytes sent during each run (includes Docker's base pull for docker-cold); a row with ~0 MB did not upload its layer.
Results from before this fix are listed in `bench/KNOWN-INVALID-NUMBERS.md`.

`docker-cold` removes only what the harness created (BuildKit cache, `localhost:5000/gate|mirror/*` images, dangling images); the harness refuses to
run if containers other than `bench-registry` exist (override: `GATE_DEDICATED_HOST=1`). It is meant for the dedicated benchmark instance.

Self-test of the comparator (no Docker needed): `python3 bench/features/test_conformance.py`.

## Optimism caveats (read before quoting any number)
Gate speed numbers are an **upper bound for ctrsp's advantage**, not a CI claim; **no public speed claim** may be made from them.
- Base and push target share one local `registry:2`, so for ctrsp the base layers are a cheap same-registry cross-repo mount; in CI the base comes
  from another registry and the blobs must be streamed. A cross-registry blob-copy scenario is required.
- Docker unpacks the image into its local store (containerd snapshotter) and ctrsp does not (legitimate work saved, but it changes what is compared).
- There is no pull-back check: nothing verifies that the pushed image equals the `--layout` image or that it can be pulled and started.
- Wiping the registry repo removes links only; blobs stay in registry storage for both tools.
- The first results were produced by a ctrsp built before PR #15 (wildcards, .dockerignore); re-gate after #15.
- A remote registry (ECR in the same region) run is required before any claim. Local registry also understates network cost for every tool.

## Gate run 6 additions (PR "gate-harness-6")
- **Direction of the bytes.** The loopback counter (`lo_tx`, column 7) counts every byte once and cannot tell upload from download (rx == tx on `lo`). Columns 8-11 of `speed*/<id>.tsv`
  are therefore read from the registry containers' own eth0 counters: `xin`/`xout` = bytes registry X (localhost:5000, the base registry) received from clients (uploads) / sent to clients
  (downloads); `yin`/`yout` the same for registry Y (cross-registry scenario, else 0). GATE.md shows "registry MB up/down per run". Columns 12-13 are the registry request counts of the run
  (`regcount.py` over the registry access log: blob GET/HEAD/POST/mount/PATCH/PUT, manifest GET/HEAD/PUT); GATE.md has a request table (blob upload ops / GETs / HEADs per tool). Older 6/7-column results stay readable.
- Reading the byte columns: a registry container's `rx` also contains the clients' TCP ACKs of downloads (about 2-3% of the downloaded bytes), so "up" is slightly high on download-heavy runs and
  cannot be trusted for tiny layers; the request counts are the evidence there. `blob_up` counts POST (minus successful mount POSTs) + PATCH + PUT. A row whose build succeeded but whose target
  registry log shows no manifest PUT is marked INVALID (exit code 97, counted as a failed timed run).
- **Two scenarios, reported separately.** `-X same` (default): base and target in registry X. `-X cross`: base in X, target in registry Y (localhost:5001, a second cache-off registry:2 started by
  bench/setup.sh), so ctrsp cannot use a same-registry mount (it must stream the base layers into Y) and Docker also pushes to Y. The cross run writes `speed-cross/` and `GATE-cross.md`
  (use `-C` to skip the conformance part there). Both registries must pass `tools/selfcheck-upload.sh`.
- **Default-mode conformance for every fixture** (`DEFAULT_CONF=all`): ctrsp built WITHOUT `--inspect-base` against Docker. Since D-048 this default inspects registry bases and must be Docker-identical: fixtures carry no `KNOWN-DEFAULT:` lines any more and every difference is a FAIL and a finding (the `KNOWN-DEFAULT:` mechanism remains only for results older than D-048).
- **Fixture directives.** `Expect: ctrsp-build-error` in FEATURE.md: Docker must build and ctrsp must refuse (recorded as REFUSED, no timing, no pull-back); used for KD-004 (`copy-dest-no-slash`) and negated `--exclude`.
  `crane.txt` (`SRC DEST`, one line): adds the `crane` CONTROL tool (tar of ctx/SRC under DEST + `crane append`, tar creation inside the timing); it is shown in GATE.md and never part of a verdict.
  A base without PATH for KD-009 (`env-base-no-path`, `FROM localhost:5000/mirror/nopath:1`) is built by run-gate.sh with crane at start.
- **n >= 30 subset.** Run a subset with more iterations as its own invocation: `run-gate.sh -f "copy-file copy-dir copy-large-context multistage-copy-from add-tar-extract env-label-user" -n 30 -l 30 -o <dir>`
  (and again with `-X cross -C`); analysis with `python3 bench/v2/analyze.py <dir>` (bootstrap CIs of the median and of the ratio; it reads `speed/` and `speed-cross/` as separate series `cold` / `cold-xreg`).
- **ECR needs an instance role with ECR access (D-037).** Instances launched before D-037 lack it: relaunch. The harness itself does not run ECR scenarios yet.
- Self-tests: `python3 bench/features/test_harness.py` (regcount, report columns, cross flags, refusal rows, analyze reading the new TSV), `python3 bench/features/test_conformance.py`, `python3 bench/v2/test_analyze.py`.

## Output (`bench/features/results/<date>/`)
`GATE.md` (table + conformance details), `environment.txt` (docker/buildx/crane/go versions, kernel, CPU, instance type, **ctrsp git SHA and binary
sha256**, iterations, method), `bases.env`, `BASES`, `conformance/<id>.{json,txt}`, `speed/<id>.tsv`
(`pass iter position tool seconds exit lo_tx_bytes`), `logs/`. Failed runs (exit != 0) are excluded from medians and named in the table.

## Caveats
Local registry only (network cost understated, as in bench/README.md); single instance and day; n is 10 or 5, so read the ranges. Raw results
contain the host name; scrub before anything goes public. The gate checks equality with Docker, not that either output is "right".
