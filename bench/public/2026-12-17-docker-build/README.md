# ctrsp and docker build: timings from 17 December 2026

The raw data behind the blog post "How much faster ctrsp builds than docker build, and why".

## What was measured
Two Dockerfiles, built and pushed again and again by `ctrsp build` and by `docker buildx build`:

- `Dockerfile.java`: `eclipse-temurin:21-jre`, a 49.3 MB Spring Boot style jar, `COPY --chown`.
- `Dockerfile.dotnet`: `mcr.microsoft.com/dotnet/aspnet:10.0`, an ASP.NET Core publish folder of 464 files, 24.2 MB.

`gen-apps.py` generates both build contexts; the same seed gives the same bytes (the hash is in `trees.txt`).

Four series per application, compared in pairs, never across:

| series | state before every run |
|---|---|
| `docker-first` | Docker's build cache pruned and every image removed, so the base image is pulled |
| `ctrsp-first` | an empty ctrsp cache directory, so ctrsp reads the base image's layers once to index their paths |
| `docker-again` | the base image and Docker's build cache from the previous run are present |
| `ctrsp-again` | ctrsp's path index from the previous run is present |

Every run: page cache dropped; a new small file added to the copied folder, so every run builds and uploads a new layer;
build and push timed together; a new tag in a repository that already holds the base image, so no run uploads the base.
Docker ran with `--provenance=false --sbom=false` and pushed directly (`--output type=image,push=true`). One discarded
warm-up, then 30 timed runs per series.

## Where
One AWS c7i.xlarge (4 vCPU Intel Xeon Platinum 8488C, 7.6 GiB), us-east-1, Ubuntu 24.04, kernel 7.0.0-1021-aws.
Docker 29.1.3 (containerd image store), buildx 0.30.1. `local/`: a `registry:2` on the same machine. `ecr/`: Amazon ECR
in the same region (the account id is replaced by `ACCOUNT`).

## Files
`timings.tsv` (one row per run: app, series, run, warm-up flag, seconds, exit code, blob uploads seen in the local
registry's log), `postcheck.tsv` (the last image of every series has the base's layers plus two and the right
entrypoint), `environment.txt`, `bases.txt` (base digests), `order.txt` (series order), the Dockerfiles as built, and
`report.md`. Recompute the report with `python3 analyze.py local` (Python 3 standard library only).

## How to reproduce
On an Ubuntu 24.04 amd64 machine with Docker, buildx, Python 3 and ctrsp:

1. Start a registry without its blob descriptor cache (with the cache, a deleted repository can still answer that it
   has a blob, and uploads get skipped):
   `docker run -d --name bench-registry -p 127.0.0.1:5000:5000 -e REGISTRY_STORAGE_CACHE_BLOBDESCRIPTOR= registry:2`
2. Generate the build contexts: `python3 gen-apps.py apps` (check the printed hash against `trees.txt`).
3. Copy each base image's linux/amd64 manifest (digests in `bases.txt`) into the target repository, for example
   `localhost:5000/bench-v3/java:base`, with any registry copy tool (`docker buildx imagetools create` can do it).
   Use `local/Dockerfile.java` and `local/Dockerfile.dotnet` with `FROM` pointing at your copy.
4. For every run: add a file with new content to the copied folder (`build/financialweb04/` or `publish/`), drop the
   page cache (`sync; echo 3 | sudo tee /proc/sys/vm/drop_caches`), then time one of:
   - `docker buildx build --provenance=false --sbom=false --platform linux/amd64 -f Dockerfile.java --output type=image,name=localhost:5000/bench-v3/java:run-N,push=true,registry.insecure=true .`
     For a first build, run `docker buildx prune -af` and remove the images this test created beforehand.
   - `CTRSP_CACHE_DIR=DIR ctrsp build -f Dockerfile.java --push=localhost:5000/bench-v3/java:run-N --insecure --quiet .`
     For a first build, use a new empty `DIR` every time; for "again", keep the same `DIR`.
5. Record the times in the format of `timings.tsv` and run `python3 analyze.py <directory>`.

Our numbers came from ctrsp built with Go 1.27.5 from the code released as v0.1.0-beta.8 (project commit e34e7704;
the release contains the same ctrsp source).
