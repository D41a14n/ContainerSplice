# Changelog

What changed between public versions of `ctrsp`. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Versions are the tags of this repository. **Digest changes** lists the cases where the same Dockerfile and files give a
different image digest than with the version before, so that you know when a rebuild changes your images.

## [Unreleased]

> **Every image digest changes with this version, and from now on with every new ctrsp version.** Each image now
> records the ctrsp version in its history. If you compare image digests in CI or pin them elsewhere, expect new digests
> after upgrading. The same Dockerfile and files, built with the same ctrsp version, still give the same digest.

### Added
- **Image history like Docker's:** one history entry per instruction, with the same text as Docker, so `docker history`
  shows the same steps. Before, settings-only instructions (`ENV`, `LABEL`, `USER`, `EXPOSE`, `CMD` and others) had no entry.
- **More than Docker records:** each history entry names the builder (`ctrsp` and its version) and, for `COPY`, `ADD` and
  `WORKDIR`, what the step added (files, directories, bytes) or why it added no layer.
- **Annotations:** `org.opencontainers.image.base.name` and `org.opencontainers.image.base.digest` name the base image,
  and `org.containersplice.dockerfile.digest` holds the sha256 of the Dockerfile. An empty `--annotation` value removes
  one of them, e.g. `--annotation org.containersplice.dockerfile.digest=`.
- **`ONBUILD` in the history** (Docker does not record it): an entry `ONBUILD <trigger>`, and in images built on it, the
  fired trigger's entry says "from ONBUILD of the base".

### Changed
- Image layers are compressed with Go's own gzip code again, instead of the fixed copy from beta.9. A new ctrsp version
  built with a newer Go can compress differently; every release changes digests anyway (see below).

### Fixed
- The base image's own annotations (for example Alpine's version and source) were copied into the new image, which then
  claimed to be the base. They are no longer copied.
- The image's `created` time was the base image's date; it is now the build epoch (`SOURCE_DATE_EPOCH`, else 1970-01-01),
  like every other time in the image.
- A push with `--annotation` uploaded the base layers again instead of mounting them from the base's repository.

### Digest changes
- Every image gets a new digest: the history, the `created` time and the annotations change.
- **From this version on, every new ctrsp version changes the digest of every image**, because each image records the
  ctrsp version in its history. The same Dockerfile and files, built with the same ctrsp version, give the same digest.

## [v0.1.0-beta.9] - 2026-12-29

### Added
- `ctrsp version --check` says whether a newer version exists. It downloads one small file from the download host,
  only when you run it, and sends nothing about you or your builds. Builds never make this request.

### Changed
- Image layers are compressed with a fixed copy of Go 1.27.5's gzip code, kept in this repository. A newer Go version
  no longer changes image digests; only a deliberate change to that copy can, and it will be listed here.
- `github.com/docker/cli` 29.10.2 and `github.com/moby/buildkit` 0.35.2 (patch releases; nothing ctrsp uses changed).

### Fixed
- `--chown` with a numeric id and `--unknown-user` / `--unknown-group` check the range of the number on every platform.
  ctrsp compiles for 32-bit systems again, where ids above 2147483647 are refused instead of read wrongly.

### Digest changes
- None. The fixed copy compresses exactly as beta.8 does.

## [v0.1.0-beta.8] - 2026-12-17

### Added
- `COPY --chown` and `ADD --chown` accept user and group names (`--chown=node:node`, `--chown=nonroot`,
  `--chown=app:1000`, `--chown=:group`), not only numbers. Names are looked up in `/etc/passwd` and `/etc/group` of the
  image being built, as Docker does; this reads files and runs no code.

### Changed
- Built with Go 1.27.5. Go 1.27 compresses layers differently: the files in the image are the same, but the compressed
  layers are not, and they can be somewhat larger or smaller depending on their content.

### Digest changes
- Every image that adds a layer (`COPY`, `ADD`) gets a new digest once, because of the new compression. Rebuilding with
  beta.8 again gives the same digest each time.

## [v0.1.0-beta.7] - 2026-12-12

### Fixed
- **Host path in images.** With `--build-context NAME=DIR` and `FROM NAME`, the absolute path of `DIR` was written into the
  image history, so anyone who pulls the image could see the builder's folder. The history entry is now
  `FROM NAME (build context)`.
- On Windows, `ctrsp build .` failed when the folder was typed in a different letter case than it is stored
  (`c:\myapp` for `C:\MyApp`). A build context reached through a symlink failed the same way on Linux and macOS.
- `ADD` of `.tar.xz` archives applies the memory limit for the xz dictionary to every block, not only the first one
  (`ulikunitz/xz` 0.5.18).
- The `ctrsp check` warning for an undefined variable says that `check` does not read the base image, instead of saying
  the variable is empty. `ctrsp build` reads the base and uses its value.

### Changed
- Built with Go 1.26.12 (security fixes in `net/http`).
- `github.com/docker/cli` 29.10.1, used by `ctrsp login` and `ctrsp logout`.

### Digest changes
- Images built with `FROM` a directory build context (`--build-context NAME=DIR`) get a new digest once, because the
  history entry no longer contains the folder path. The digest no longer depends on where the folder is.

## [v0.1.0-beta.6] - 2026-12-10

Same features as v0.1.0-beta.5, which was never published: its release run stopped at a faulty check in the release
workflow, before anything was built. The blog post "Why there is no version 5" explains why.

### Added
- `ctrsp login REGISTRY -u USER --password-stdin` and `ctrsp logout REGISTRY`. They write the same `config.json` as
  `docker login` and use its credential helpers, so ctrsp, Docker and other tools share one login.
- `MAINTAINER` in `ctrsp build`: sets the image's `author` field, as Docker does.
- `COPY --parents` in `ctrsp build`, as in Docker. Before, `ctrsp check` accepted it but `ctrsp build` refused it.

### Changed
- `COPY --link` and `ADD --link` build the layer as Docker does: on an empty base, with the directories above the
  destination in the layer, owned as `--chown` says. Before, `--link` was accepted and had no effect.
- Every feature compared with `docker buildx` is marked Supported in [docs/language.md](docs/language.md).

### Digest changes
- Images built with `COPY --link` or `ADD --link` (without `--chmod`) to a destination below `/` can get a new digest
  once. Other builds are unchanged; `MAINTAINER` and `COPY --parents` failed before.

## [v0.1.0-beta.5] - not published

The release run stopped before anything was built; see v0.1.0-beta.6.

## [v0.1.0-beta.4] - 2026-11-28

### Changed
- Before publishing, every macOS and Windows binary runs on a real machine of its kind (Apple silicon, Intel Mac,
  Windows x64, Windows arm64). After publishing, the one-line install is tested on each.

## [v0.1.0-beta.3] - 2026-11-28

### Fixed
- Alpine packages of pre-releases have versions `apk` accepts (`0.1.0_beta3`), so `apk add ctrsp` installs the newest
  one.

## [v0.1.0-beta.2] - 2026-11-28

### Added
- macOS binaries (Apple silicon and Intel) and `ctrsp-setup` on macOS. They are not signed by Apple during the beta.

## [v0.1.0-beta.1] - 2026-11-28

The first published version. `ctrsp build` builds images from a Dockerfile without `RUN` and without a daemon:
`FROM`, `COPY` and local `ADD`, the metadata instructions, multi-stage builds, `ONBUILD`, heredocs, `.dockerignore`,
multi-platform builds, named build contexts and provenance; output to an OCI layout, a registry or a Docker archive.
Packages for Debian and Ubuntu (apt), Fedora and RHEL (rpm) and Alpine (apk), and binaries for Linux and Windows
(amd64 and arm64). The full list is in [docs/language.md](docs/language.md).

## [v0.1.0-beta.0] - 2026-11-28

Tagged but not completed: the release run stopped while publishing. Use v0.1.0-beta.1 or later.

[Unreleased]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.9...HEAD
[v0.1.0-beta.9]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.8...v0.1.0-beta.9
[v0.1.0-beta.8]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.7...v0.1.0-beta.8
[v0.1.0-beta.7]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.6...v0.1.0-beta.7
[v0.1.0-beta.6]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.4...v0.1.0-beta.6
[v0.1.0-beta.5]: https://github.com/D41a14n/ContainerSplice/tree/v0.1.0-beta.5
[v0.1.0-beta.4]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.3...v0.1.0-beta.4
[v0.1.0-beta.3]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.2...v0.1.0-beta.3
[v0.1.0-beta.2]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.1...v0.1.0-beta.2
[v0.1.0-beta.1]: https://github.com/D41a14n/ContainerSplice/compare/v0.1.0-beta.0...v0.1.0-beta.1
[v0.1.0-beta.0]: https://github.com/D41a14n/ContainerSplice/tree/v0.1.0-beta.0
