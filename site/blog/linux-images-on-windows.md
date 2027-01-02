---
title: Linux container images on Windows, without Docker
description: ctrsp is a native Windows program that builds Linux container images from your Dockerfile, with no Docker, no WSL and no virtual machine. A .NET walkthrough.
date: 2026-12-12
status: published
---

# Linux container images on Windows, without Docker

Your team writes .NET on Windows. Your laptops run Windows, your build agents run Windows, and your services run on
Linux, in Kubernetes or a cloud container service. Somewhere in between, someone has to turn the build output into a
Linux container image.

On Windows that is harder than it should be:

- **Docker Desktop** builds Linux images inside a Linux virtual machine (WSL 2 or Hyper-V). It needs virtualization
  on the machine, and larger companies need a paid Docker subscription for it.
- **Docker Engine on Windows Server**, the usual setup on Windows CI agents, builds Windows containers only.
- So the image step often moves to a separate Linux agent, just to copy a folder into an image.

## What the image step really does

Look at a typical Dockerfile for an ASP.NET Core service, written for an application that `dotnet publish` already built:

```dockerfile
FROM mcr.microsoft.com/dotnet/aspnet:10.0@sha256:e4f02c02f087efd1...
LABEL org.opencontainers.image.title="financialweb04"
ENV DOTNET_ENVIRONMENT=Production
WORKDIR /app
COPY publish/ /app/
USER $APP_UID
EXPOSE 8080
ENTRYPOINT ["dotnet", "Financialweb04.dll"]
```

Nothing in it runs. It takes Microsoft's runtime image, adds the published folder and sets the working directory, the
user, the port and the start command. A container image is exactly that: layers (tar files) plus a little JSON.
Writing tar files and JSON doesn't need Linux.

## ctrsp builds it on Windows

[ContainerSplice](index.html) is an open-source tool for these file-only Dockerfiles. Its command, `ctrsp`, is a
native Windows program. It reads the same Dockerfile and writes the Linux image itself: no Docker, no WSL, no
virtual machine.

```powershell
# install (checks the SHA-256 checksum, adds ctrsp to PATH)
irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex

# build the application for Linux, on Windows
dotnet publish -c Release -r linux-x64 --self-contained false -o publish

# build the Linux image
ctrsp build --platform linux/amd64 -t financialweb04:1.4.2 -o type=docker,dest=financialweb04.tar .
```

`dotnet publish -r linux-x64` already cross-compiles for Linux on Windows. ctrsp adds the missing piece: the image.
`--platform linux/amd64` picks the Linux variant of the base image. The result is a normal image file that
`docker load` reads on any Linux machine; with `--push=<registry>/<name>:<tag>` it goes to your registry instead.

We ran exactly this example on Windows Server 2025, with no Docker and no WSL installed: a new ASP.NET Core app,
`dotnet publish` with the .NET 10 SDK, then `ctrsp build`. On Linux, `docker load` and `docker run` started it, it
answered on port 8080, and it ran as user 1654, the `$APP_UID` of Microsoft's image. The image built on Windows had the
same digest as one built on Linux from the same folder with the same ctrsp version.

Windows files have no Unix permissions, so files copied on Windows arrive as `0644`. That's fine here, because the
container starts `dotnet`. If the image starts a script or a self-contained program directly, set the permission
with `COPY --chmod=755`.

## Why this is more than a workaround

- **One build agent type.** The Windows agent that compiles the service also builds its image. No Linux agent, no
  privileged Docker-in-Docker, no VM to keep patched.
- **Nothing executes.** ctrsp refuses `RUN` by design, so a build can't run downloaded code. The only network access
  is to the registries the build names, plus usage reports if you turn them on (off by default).
- **No administrator rights needed:** without them, the setup script installs ctrsp for your user only.

## What it doesn't do

ctrsp is for images that only copy files and set metadata. If your Dockerfile installs packages with `RUN`, move that
into a base image (built once, elsewhere) or keep using Docker for that image. The supported instructions are listed
on the [instructions page](instructions.html).

## Try it

```powershell
irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex
ctrsp check -f Dockerfile
```

`ctrsp check` tells you whether your Dockerfile fits, without building anything. It doesn't download the base image,
so for this Dockerfile it notes that `$APP_UID` is not defined in the file; the build takes it from Microsoft's image. It's a public beta: if a Dockerfile
doesn't build, or builds something different from `docker build`, tell us with `ctrsp feedback` or on
[GitHub](https://github.com/D41a14n/ContainerSplice).
