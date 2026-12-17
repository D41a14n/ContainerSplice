---
title: Your Dockerfile doesn't need a daemon
description: Most Dockerfiles only copy build output onto a base image and set metadata. ctrsp builds them without a Docker daemon, without root and without running anything.
date: 2026-12-08
status: published
---

# Your Dockerfile doesn't need a daemon

Open the Dockerfile of the last service you shipped. There's a good chance it looks something like this:

```dockerfile
FROM eclipse-temurin:21-jre@sha256:6685f53f44eb3e48...
LABEL org.opencontainers.image.title="financialweb04" com.example.team="payments"
ENV SPRING_PROFILES_ACTIVE=prod JAVA_TOOL_OPTIONS="-XX:MaxRAMPercentage=75"
WORKDIR /financialweb04
COPY --chown=10001:10001 build/financialweb04/ /financialweb04/
USER 10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "/financialweb04/apps/web/financialweb04.jar"]
```

The compiler already ran, in an earlier CI step. The tests already ran. This Dockerfile does two things: it puts
the build output on top of a base image, and it sets metadata: environment, user, port, entrypoint.

Yet building it the usual way needs a Docker daemon, root or a privileged CI runner, often Docker-in-Docker. On
Windows it needs a Linux virtual machine. All that, to copy a directory and write a few lines of JSON.

## An image is files plus JSON

A container image is less magical than the tooling suggests. It is:

- a list of **layers**, each a tar file of files to add;
- a **config**, a small JSON document with the entrypoint, environment, user, working directory and labels;
- a **manifest** that names the config and the layers by their SHA-256 digests.

Adding your binary means writing one new tar file, computing its digest, appending it to the layer list and editing
a few JSON fields. No process has to run. No container has to start. You don't even need the base image's layers on
disk: the registry already has them, so the new image can just refer to them.

## ContainerSplice

[ContainerSplice](index.html) is an open-source tool that does exactly that, from the
Dockerfile you already have. Its command is `ctrsp`:

```console
$ ctrsp build --push=docker.io/yourorg/financialweb04:1.4.2 .
```

![On a Linux machine without a Docker daemon, ctrsp builds the image and pushes it to a registry; on a second machine, docker run starts it and curl gets an answer](demo-linux.gif)


It reads `FROM`, `COPY`, `ADD` (local files), `WORKDIR`, `ENV`, `ARG`, `LABEL`, `USER`, `EXPOSE`, `VOLUME`,
`STOPSIGNAL`, `ENTRYPOINT` and `CMD`, including `COPY --chown` and `--chmod`, and `COPY --from` another image.
It writes your files as a new layer on top of the base image and pushes the result to your registry, often
without downloading the base image's layers.

And it refuses `RUN`, on purpose, with an explanation.

## Why refusing RUN is a feature

A `RUN` line executes code at build time: a package manager, a download script, whatever is in the base image. That
is where builds pick up a new library version you didn't ask for, or a network failure, or something worse.

ctrsp has no way to execute anything from the Dockerfile. That gives you three properties you can rely on:

- **Nothing from the Dockerfile is executed.** A build can't run downloaded code.
- **The only network access is to the registries your build names**, plus usage reports if you turn them on (off by
  default). No package mirrors, no install scripts.
- **No privileges.** ctrsp is a normal program run by a normal user. No daemon, no root, no socket to mount.

If your image needs `RUN`, keep using Docker or BuildKit for that image. ctrsp is for the many images that don't.

## Linux images, built on Windows

Because ctrsp only writes files and JSON, it doesn't care which operating system it runs on. On a Windows Server
machine with no Docker, no WSL and no virtual machine, it builds a Linux image that then runs on Linux:

![On Windows Server without Docker or WSL, dotnet publish and ctrsp build push a Linux image; a Linux machine runs it](demo-windows.gif)


```powershell
irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex
ctrsp build --platform linux/amd64 --push=docker.io/yourorg/financialweb04:1.4.2 .
```

That matters on Windows CI runners, where Docker Engine builds Windows containers only, and on laptops where
Docker Desktop isn't installed or isn't allowed.

## In CI: no Docker step at all

A GitHub Actions job that builds the service and ships it as an image to GitHub Container Registry, without
`docker/setup-buildx-action`, without privileges:

```yaml
name: image
on: { push: { branches: [main] } }
permissions: { contents: read, packages: write }
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-java@v4
        with: { distribution: temurin, java-version: '21' }
      - run: ./gradlew --no-daemon bootJar   # writes build/financialweb04/apps/web/financialweb04.jar
      - name: Install ctrsp
        run: curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh -s -- --dir "$HOME/.local/bin"
      - name: Registry login (writes ~/.docker/config.json)
        run: |
          mkdir -p ~/.docker
          auth=$(printf '%s:%s' "${{ github.actor }}" "${{ secrets.GITHUB_TOKEN }}" | base64 -w0)
          printf '{"auths":{"ghcr.io":{"auth":"%s"}}}' "$auth" > ~/.docker/config.json
      - run: ctrsp build --push=ghcr.io/${{ github.repository }}:${{ github.sha }} .
```

ctrsp reads the same `~/.docker/config.json` as `docker login`, so if your pipeline already
logs in some other way, keep it.

## Can I trust the binary?

ctrsp is open source. Release binaries are built in the public repository's CI, the packages and the checksum list
are signed, and the [verify page](verify.html) shows how to rebuild a release from
source and get the same bytes.

## Try it

```bash
curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh      # Linux, macOS
irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex         # Windows
```

There are also apt, dnf, zypper and apk repositories; see the [install page](install.html).

It's a public beta. If one of your file-only Dockerfiles doesn't build, or builds something different from
`docker build`, that's the feedback we want: `ctrsp feedback` or an issue on
[GitHub](https://github.com/D41a14n/ContainerSplice).
