---
title: ContainerSplice: more than 2 times faster than docker build
description: Measured on AWS with Docker 29.1.3 and two real Dockerfiles, docker build took 1.7 to 5.8 times as long as ctrsp to build and push, 2.7 times on average. First build against first build, rebuild against rebuild; how we measured and where the time goes.
date: 2026-12-18
status: published
evidence: bench/public/2026-12-17-docker-build bench/v3
qa: PR #285
---

# ContainerSplice: more than 2 times faster than docker build

Here is the Dockerfile from our [first post](blog-dockerfile-without-daemon.html), a Java service:

```dockerfile
FROM eclipse-temurin:21-jre@sha256:aefbdc418c9bc16e...
LABEL org.opencontainers.image.title="financialweb04" com.example.team="payments"
ENV SPRING_PROFILES_ACTIVE=prod JAVA_TOOL_OPTIONS="-XX:MaxRAMPercentage=75"
WORKDIR /financialweb04
COPY --chown=10001:10001 build/financialweb04/ /financialweb04/
USER 10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "/financialweb04/apps/web/financialweb04.jar"]
```

We built it, and the ASP.NET Core one from our [Windows post](blog-linux-images-on-windows.html), 30 times each with
`ctrsp` and with `docker build`, on the same machine, pushing to the same registry. In all eight comparisons below,
`docker build` took 1.7 to 5.8 times as long as ctrsp: 2.7 times on average (geometric mean), and more than twice as
long in six of the eight. This post gives the numbers, says what we did to keep the comparison fair, and explains
where we think the time goes.

## The numbers

Median of 30 runs, build and push together, on a 4 vCPU AWS machine (c7i.xlarge), Docker 29.1.3 with BuildKit, on 17
December 2026:

| Push to | Build | Java service (49 MB jar) | ASP.NET Core service (464 files) |
|---|---|---|---|
| registry on the same machine | first build, nothing cached | Docker 9.38 s, ctrsp 3.61 s | Docker 6.32 s, ctrsp 2.73 s |
| registry on the same machine | again, cache present | Docker 3.55 s, ctrsp 0.76 s | Docker 2.92 s, ctrsp 0.50 s |
| Amazon ECR, same region | first build, nothing cached | Docker 10.10 s, ctrsp 5.29 s | Docker 7.09 s, ctrsp 4.20 s |
| Amazon ECR, same region | again, cache present | Docker 4.53 s, ctrsp 1.96 s | Docker 3.56 s, ctrsp 1.40 s |

As ratios: a first build took Docker 2.3 to 2.6 times as long as ctrsp with the local registry and 1.7 to 1.9 times
with ECR; a later build 4.7 to 5.8 times and 2.3 to 2.5 times. Every 95% confidence interval is narrow and well above
1.

![Bar chart of the table above: build and push times for docker build and ctrsp, Java and ASP.NET Core, first build and again, with a registry on the same machine and with Amazon ECR. Docker's time as a multiple of ctrsp's: 2.6, 4.7, 2.3 and 5.8 with the local registry; 1.9, 2.3, 1.7 and 2.5 with ECR.](blog-speed-chart.png)

## Fair comparisons

Our first attempt at this post used older measurements, and our own review found two ways they favoured ctrsp. Both
are fixed here.

- **Same state on both sides.** "First build" means nothing cached for either tool: Docker has no build cache and no
  images, so it pulls the base image; ctrsp has an empty cache, so it reads the base image's layers once. "Again"
  means both tools kept what the previous run left: Docker its base image and build cache, ctrsp a small index of the
  base image's paths. "Again" is the normal state of a machine that has built the image before. We never compare a
  cached tool with an uncached one.
- **Same upload.** The base image was already in the target repository before the first timed run, and every run
  pushed a new tag there, so neither tool uploads the base. The local registry's log confirms it: ctrsp uploaded 2
  blobs per run, the new layer and the image configuration; Docker 2 as well, and 3 in its first builds (its `WORKDIR`
  layer differs after a wipe, ctrsp's is the same every time).
- **Every run is a real build.** Each run adds a new file to the copied folder, so every run produces a new layer and
  uploads it. The images of both tools had the same structure: the base's 6 layers plus 2.
- **One thing we'd change next time:** for each application, the 30 ctrsp runs came before the 30 Docker runs of the
  same pair. Each tool's runs were consecutive, because Docker's first-build runs wipe the state its later runs need.
  Within a series the first and last runs differ by at most 9%, far less than the gaps, but the next run will
  alternate.

## Where the time goes

**Most of the difference is in the build, not in the upload.** With the registry on the same machine the upload costs
little; there Docker's later Java build took 3.55 s and ctrsp's 0.76 s. Pushing to ECR added 0.6 to 1.0 s to Docker's
builds and more, 0.9 to 1.7 s, to ctrsp's: most to ctrsp's first builds, which also download the base layers from ECR.
So the gap narrows with a remote registry, but it stays.

![Two rows of steps. docker build: send the folder to BuildKit, copy into a snapshot of the base, write the layer from the snapshot, export to the image store, push. ctrsp build: read each file once and write it into the compressed layer, check the destination paths in the index of the base's paths, push. A first build adds: for docker build, pull the base image and unpack it to disk; for ctrsp, download the base layers once and read only their file lists. Neither tool uploads the base image in our runs.](blog-speed-steps.png)

**A later build** is where the tools differ most. `docker build` sends the folder to its builder, BuildKit, runs the
`COPY` in a snapshot on top of the base image, writes the new layer from that snapshot, and exports the result to its
image store before pushing. ctrsp reads each file once, writes it straight into the compressed layer, and checks the
destination paths against its small index of the base image's paths; it never touches the base image itself, because
the new image refers to the base layers the registry already has. We haven't profiled BuildKit step by step, so we
can't say how its 3.55 s divide between those steps; what we measured is the total.

**A first build** narrows the gap, because both tools have to look at the base image. Docker downloads it and unpacks
it to disk before it can build on it. ctrsp downloads the base layers once and reads only their file lists, to know
which paths are directories; it doesn't unpack them. That reading is most of ctrsp's first build: 3.61 s against 0.76
s for a later one.

## What we didn't measure

- **An unchanged rebuild.** When nothing in the input changed and everything is cached, `docker build` finds every
  step in its cache and does no work. In an earlier measurement, which we haven't published, that ranged from 8% less
  time than ctrsp to 31% more. ctrsp has no build cache and always builds. In CI, where every commit changes the
  input, that case is rare; on a developer machine rebuilding the same tree it is common.
- **Other setups:** a busy shared CI runner, other regions, a registry across the internet, Arm machines, a warm page
  cache, other applications.

## How we measured

- **Machine:** one new AWS c7i.xlarge (4 vCPU Intel Xeon Platinum 8488C, 7.6 GiB), us-east-1, Ubuntu 24.04, kernel
  7.0.0-1021-aws, deleted after the run.
- **Tools:** Docker 29.1.3 with the containerd image store and buildx 0.30.1, `docker buildx build` pushing directly
  with provenance and SBOM attestations off; ctrsp built with Go 1.27.5 from the code released as v0.1.0-beta.8 (the
  measurement ran on that code before the release).
- **Registries:** `registry:2` on the same machine, and Amazon ECR in the same region.
- **Applications:** the two Dockerfiles from our earlier posts, with generated build contexts: a 49.3 MB Spring Boot
  style jar for Java, and a 464-file, 24.2 MB publish folder for ASP.NET Core. The bases are pinned by digest.
- **Runs:** for each application and tool state, one discarded warm-up and 30 timed runs, with the page cache dropped
  before every run. 0 runs failed.

The Dockerfiles, the generator for the build contexts, every timing and the analysis script are in the project
repository on [GitHub](https://github.com/D41a14n/ContainerSplice/tree/main/bench/public/2026-12-17-docker-build).

## Conclusion

For Dockerfiles that copy build output onto a base image, ctrsp built and pushed in less time than `docker build` in
every case we measured: `docker build` took 1.7 to 2.6 times as long for a first build with nothing cached, and 2.3 to
5.8 times as long for the builds after it; 2.7 times on average. Our reading is that the difference comes from the
work ctrsp doesn't do: no snapshot of the base image, no image store, and, after the first build, no look at the base
image at all. A remote registry narrows the gap but doesn't close it.

If your Dockerfile needs `RUN`, keep using Docker for it. For the ones that don't, try ctrsp: the [install
page](install.html) has every package. If your own numbers differ from ours, we want to hear it: `ctrsp feedback` or
an issue on [GitHub](https://github.com/D41a14n/ContainerSplice).
