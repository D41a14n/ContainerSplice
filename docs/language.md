# ContainerSplice language (v1)

ContainerSplice reads ordinary Dockerfiles. The language is the Dockerfile language minus everything that executes code.
Parsing is done by BuildKit's own Dockerfile parser (D-014), so syntax, quoting, line continuations, heredocs and
`${VAR:-default}` expansion behave exactly as in Docker. What ContainerSplice adds is a policy: each statement is
**Supported**, **Planned** (valid Dockerfile, deliberately not in v1; refused with a clear error) or **Rejected**
(will not be supported). Nothing is ever silently ignored.

`ctrsp check -f Dockerfile` applies this policy without building. Exit codes: `0` ok, `1` invalid or unsupported
Dockerfile (or a failed build), `2` usage or I/O error. The command line is described under "Command line (D-073)" below.

A feature marked **Experimental** has not passed the gate yet. The gate compares each supported feature with
`docker buildx` (same Dockerfile, same base, image contents compared) and times both builds; a feature leaves Experimental
only when it passes. See [the gate](FEATURE-GATE.md). In the gate run of 2026-12-03 (D-096) every feature that has a
gate fixture passed: the image of each fixture matches `docker buildx` 0.30.1, for the first build on a machine as well as
for a later one. `MAINTAINER`, the `# escape=` and `# syntax=` directives, `COPY --parents` and `COPY --link` passed their own gate run on
2026-12-08 (fixtures `maintainer`, `escape-directive`, `syntax-directive`, `copy-parents`, `copy-parents-base-dir`, `copy-link`;
`bench/features/results/2026-12-08-2/`), on the same terms. Multi-platform builds are checked by
their own probe (see "Multi-platform builds" below). Three gated fixtures pass with a known, documented difference from Docker;
other deliberate differences are described in the sections below:

- **KD-017** (`ADD` of a local archive, intentional): setuid, setgid and sticky bits of entries extracted from an archive
  are cleared (a 1777 directory becomes 0777). An archive is treated as untrusted input; set special bits explicitly with
  `--chmod` if they are needed.
- **KD-018** (`WORKDIR` on a directory that already exists, intentional, D-141): Docker writes an empty layer (no file
  in it) for such a WORKDIR; ctrsp writes no layer and marks the step's history entry "no layer" (`empty_layer`), with the
  comment "directory exists, no layer". Files, settings and history text are the same; the image has one layer fewer. The
  gate accepts exactly this difference and nothing else in the layer count.
- **KD-019** (`ONBUILD` in the history, intentional, D-141): ctrsp writes a history entry `ONBUILD <trigger>`, marked "no
  layer", with the comment "trigger stored, runs in images built on this one"; Docker writes none. In an image built on it,
  the entry of each fired trigger says "from ONBUILD of the base" in its comment. The gate sets these ctrsp-only entries aside.
- **KD-011** (`COPY --chmod`, intentional): when the `--chmod` mode gives the owner no permission at all (for example
  `000`, `007` or `070`), a directory that COPY creates (an implicit parent or the destination directory) gets 0755.
  Docker applies the mode to those directories too, which would make a directory such as `/etc` unusable.
- **KD-009** (base image without `PATH`, low): BuildKit adds the default `PATH` to the config of a base image that has
  none; ctrsp leaves the base image's config as it is.

## Statement table

| Statement / feature | Status | Notes |
|---|---|---|
| `FROM image[@sha256:...]`, `FROM scratch`, `FROM stage` | Supported v1 | `--platform=` (and `ctrsp build --platform a,b`, D-064), `AS name`, variables from pre-FROM `ARG` are expanded. `--strict` (`Options.Strict`) requires external images to be digest-pinned. |
| Multi-stage builds | Supported v1 (gated 2026-12-03, D-096) | Stage names are case-insensitive; duplicates are an error. `ENV` is inherited when a stage uses an earlier stage as base; `ARG` is not (as in Docker). |
| `COPY src... dest` (build context) | Supported v1 | `--chown` (numbers or user/group names, D-134; names gated 2026-12-12), `--chmod`, `--link`, `--parents`, `--exclude` (`--exclude` gated 2026-12-03, D-096; `--link` and `--parents` gated 2026-12-08); heredoc sources (`COPY <<EOF /path`). |
| `COPY --from=<stage name or index>` | Supported v1 (gated 2026-12-03, D-096) | Must name an *earlier* stage. See "Multi-stage in `ctrsp build`" below. |
| `COPY --from=<external image>` | Supported v1 (gate PASS: `bench/features/results/2026-11-19-copy-from-image/`; D-090) | Reads the image's merged filesystem for the target platform (as BuildKit; each platform of a multi-platform build reads its own), as for a stage. A value that looks like a path (`/...`, `./...`) is refused (use `--build-context NAME=oci-layout://DIR`), and so is `--from=scratch`. As for `FROM`, a bare name that is also an OCI layout directory in the working directory (`tools/` holding an `index.json`) is read from that directory, not from the registry (follow-up: registry only for `COPY --from`). `--parents`/`--exclude` with `--from` are refused, as before. `--strict` requires a digest. A name that matches a stage defined later is an error, as in BuildKit. |
| `ADD` local sources | Supported v1 (gated 2026-12-03, D-096; known difference KD-017, see below) | Files, directories and wildcards behave like `COPY`; a local tar archive (plain, gzip, bzip2, xz, recognised by content) is extracted into the destination directory. See "ADD in `ctrsp build`" below. |
| `ADD` URL / git source, `--checksum`, `--keep-git-dir`, `--unpack` | Planned | Needs network at build time and a mandatory checksum, so the result would depend on what a server returns. Download and verify the file yourself, then `COPY` it. |
| `WORKDIR`, `ENV`, `LABEL`, `USER`, `EXPOSE`, `VOLUME`, `STOPSIGNAL` | Supported v1 | Variables expanded with ARG and ENV (ENV wins). |
| `ENTRYPOINT`, `CMD` | Supported v1 | Exec and shell form; shell form is recorded (`Shell: true`), never executed. Not variable-expanded at build time (Docker leaves this to the runtime shell). |
| `ARG name[=default]` | Supported v1 | Before the first `FROM` (global) and inside stages. `--build-arg` overrides defaults; `ARG x` with no default inherits the global value; predefined `BUILDPLATFORM`, `TARGETPLATFORM`, `TARGETOS`, `TARGETARCH`, `TARGETVARIANT` (+`BUILD*`) are available. Undefined variables expand to empty with a warning. |
| `SHELL`, `HEALTHCHECK`, `MAINTAINER` | Supported v1 (`MAINTAINER`: gate passed 2026-12-08) | Metadata only. `MAINTAINER` warns (deprecated) and sets the config's `author` field, as Docker does (no label). `HEALTHCHECK` is never run. |
| `ONBUILD <instruction>` | Supported v1 (gate passed 2026-11-12, D-051; inherited `RUN` triggers are refused or explicitly skipped) | Stores non-RUN triggers. Supported inherited triggers are applied before child instructions; skip modes warn explicitly. See [ONBUILD policy](ONBUILD.md). |
| `ONBUILD RUN ...` | **Rejected** | Hard error (class `run-not-supported`): the image would run code in every downstream Docker build. The parser option `AllowOnbuildRun` exists for library callers but `ctrsp` does not expose it. |
| `# escape=` directive | Supported v1 (gate passed 2026-12-08) | Applied. |
| `# syntax=` directive | Supported v1 (gate passed 2026-12-08) | Recorded in `Plan.Syntax` with a warning; no external frontend is ever fetched. |
| `.dockerignore` | Supported v1 | `ParseIgnore` / `LoadIgnore` use Docker's own pattern matcher; `<Dockerfile>.dockerignore` is preferred over `<context>/.dockerignore`. |
| `RUN` (any form: shell, exec, heredoc, `--mount`, `--network`, ...) | **Rejected** | See below. |
| Unknown instructions | **Rejected** | Error names the instruction and a "did you mean" hint when close to a real one. |


"Planned" features are refused by default. `Options.AllowPlanned` lets them through the parser once the engine can
execute them.

## What `ctrsp build` executes today

`ctrsp build [flags] [CONTEXT]` (output: `--layout DIR`, `-t REF --push`, `--push=REF` or `-o`; see "Command line" below) builds a Dockerfile of one or more stages: `FROM` (registry, OCI layout,
`scratch` or an earlier stage), `COPY` and local `ADD` from the build context (literal paths and wildcards; `.dockerignore` applied; `--chown` with numbers or names, octal `--chmod`, `--parents`, `--link`), and the metadata
instructions `ENV LABEL USER WORKDIR ENTRYPOINT CMD EXPOSE VOLUME STOPSIGNAL SHELL HEALTHCHECK ARG MAINTAINER`. Anything the
parser accepts but the engine cannot do yet (`COPY --parents` or `--exclude` together with `--from` or heredoc sources,
  `COPY --parents` with `--exclude`, wildcards in `COPY --from`) fails with an explicit "not wired yet" error; nothing is skipped silently.

### Multi-stage in `ctrsp build` (Supported: gate passed 2026-12-03, D-024, D-096)

- Stages are built in file order; the **last stage is the output** (library callers can pick another with a target stage name;
  there is no `--target` flag yet). A stage that the output does not need, directly or through `FROM <stage>` and
  `COPY --from`, is skipped, as BuildKit does. Errors name the stage (`stage 1 (build)`).
- `FROM <stage>` starts from the finished image of that stage: its layers and its whole config (`ENV`, `LABEL`, `USER`,
  `WORKDIR`, `ENTRYPOINT`, `CMD`, ...). The inherited `WORKDIR` and `SHELL` are used for relative `COPY` destinations and
  shell-form commands.
- `COPY --from=<stage name or index>` copies from the stage's **final filesystem view**: all its layers merged in order, with
  whiteouts (`.wh.x`), opaque directories (`.wh..wh..opq`), overwrites and type changes applied. No filesystem is
  materialised; layers are streamed, file contents go through a temp spool, memory is proportional to the number of files.
  Sources are paths in that view (absolute, or relative to its root, not to `WORKDIR`); no wildcards yet.
- Destination rules, `--chown` (numbers or names) and `--chmod` (octal 0001-0777, file sources only) are the same as for context
  `COPY`. Differences: **modes and owners of the source are kept** (including setuid/setgid/sticky) unless `--chown` /
  `--chmod` override them; a directory source creates the destination directory with the source directory's mode and owner **over `scratch` only**: over a non-empty base ctrsp emits no destination directory entry and no implicit parents unless `--chown` is given (see Directory entries below);
  mtimes are fixed (SOURCE_DATE_EPOCH or 0).
- **Network cost (D-032, D-034).** The final image keeps the base layers as mountable remote layers (pushed by cross-repository mount, never uploaded). But a multi-stage build in which a stage rests on a registry base **downloads that base's layers whenever `COPY --from=<stage>` is used** (about 3.7 MB for alpine), even if the copied path was added by the stage itself: the source is the stage's merged view, which needs every layer to index it. Every registry layer is fetched **at most once per build** (a per-build temp-file cache serves the index pass, the content pass and the `--inspect-base` scans; layers above 256 MiB compressed, layers beyond the disk caps (`CTRSP_FETCH_CACHE_MAX_LAYER_BYTES`, default 2 GiB uncompressed per layer, `CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES`, default 8 GiB per build) and layers when the temp directory is full are streamed directly and may be fetched again; a registry that keeps cutting a layer fails the build after 2 restarts with an error naming the layer; `TMPDIR` needs room for the cached layers). `FROM <stage>` without `COPY --from` and without `--inspect-base` downloads nothing. A lazy view that avoids the download is a possible follow-up, not done.
- Source resolution follows symlinks **inside the source view only**: absolute targets restart at the view root, `..` never
  leaves it, loops fail. A symlink found inside a copied directory is copied as a symlink, verbatim. Hard links among the
  copied entries stay hard links *only if they were different names of one inode in the source*; a hard link copied alone becomes a
  regular file, and one source entry selected twice yields two independent files, never a link between the destinations.
- **Special bits (D-024, KD-008):** the context policy of D-023 (setuid/setgid/sticky cleared) does NOT apply to `COPY --from`: the
  source is an image, so its special bits are kept (believed to match BuildKit; unverified until the gate run, fixture `copy-from-setuid`) (`--normalize-modes` does not touch them either). A `--chmod` with
  special bits is still refused for `--from`.
- **Directory entries over a non-empty base (D-021 rule):** `COPY --from` emits no implicit parent directories and no entry for the
  destination root directory of a directory source unless `--chown` is given (then the base is inspected for that step, D-036), so it
  cannot overwrite a base directory's mode (for example `/tmp`). Over `scratch` they are emitted (root:root 0755 / the source directory's mode).
- **Fails loudly (not wired):** device nodes, FIFOs,
  sparse files, extended attributes and ACLs in the selected source entries, hard links whose target is missing, entries
  that sit below a symlink or file, `..` in layer entry names, `--chmod` on a directory source, wildcards, `--parents`,
  `--exclude`.

### ADD in `ctrsp build` (Supported: gate passed 2026-12-03 with known difference KD-017, D-028, D-096)

- **Files, directories, wildcards:** exactly the code path of `COPY` (destination rules, `.dockerignore`, symlink-escape check,
  `--chown`, `--chmod` and the mode rules), so they cannot drift apart. Error messages say `ADD`.
- **Local tar archives** (plain, gzip, bzip2, xz; the content decides, never the file name; a `.tar.gz` that is not a tar is
  copied as an ordinary file, like Docker): extracted in-process into the destination **directory**, with no extraction on the
  host filesystem. The archive is decompressed into one private temp file, validated, and its entries are streamed into the
  new layer with types, modes (incl. setuid), owners, symlinks and hard links kept. Several archives in one `ADD` are extracted
  in order into the same layer (later entries overwrite earlier ones). `--chown` replaces the owner of the archive's entries
  and gives the destination directory that owner; directories that exist only implicitly inside the archive stay
  `root:root` (checked against Docker). mtimes are fixed.
- **Refused (tar-slip and bombs):** entry names that are absolute or contain `..`, whiteout names (`.wh.`), relative symlinks
  that climb out of the archive root, symlinks followed by an entry below them, hard links to absolute, `..` or unknown targets
  or to non-regular files, device nodes, FIFOs, sparse files, xattrs/ACLs, more than 500000 entries, more than 2 GiB expanded (`CTRSP_ADD_MAX_BYTES` raises it; temp files go to `TMPDIR`), an xz archive with a dictionary above 64 MiB,
  names over 4096 bytes. pax global headers (`git archive`, GitHub tarballs) are skipped, not extracted. `setuid`/`setgid`/sticky bits of extracted entries are cleared (KD-017), owners are kept unless `--chown`. Whiteout names are refused in any path component, names deeper than 128 components too. Absolute symlink *targets* are allowed (rootfs tarballs use them; they are looked up in the image at
  run time and never followed while building).
- **Not wired (fails loudly):** URL and git sources, `--checksum`, `--keep-git-dir`, `--unpack`, `--chmod`
  with an archive source (Docker ignores it for extracted entries in the version we tried; not copied until the gate decides),
  zstd archives, an `ADD` that mixes archives and other sources.

### Heredoc sources in `ctrsp build` (Supported: gate passed 2026-12-03, D-030, D-096)

`COPY <<EOF /path/file`, `COPY <<-EOF`, `COPY <<'EOF'` and `ADD <<EOF` (also several heredocs in one instruction, with `--chmod`
and `--chown`). BuildKit's parser does the language work: `<<-` strips the leading tabs of the body, an **unquoted** delimiter
expands `$VAR`/`${VAR}` from `ARG` and `ENV` (`\$` is a literal dollar), a **quoted** delimiter (`'EOF'` or `"EOF"`) keeps the
body verbatim; CRLF and NUL bytes in the body are kept as written; the body of a non-empty heredoc always ends with a newline.

- The destination follows `COPY`: `COPY <<EOF /a/b` creates the **file** `/a/b`; with a trailing slash (or `.`) the file is named
  after the delimiter word (`/a/EOF`); several heredocs need a directory destination.
- Mode 0644 and owner 0:0 unless `--chmod`/`--chown` say otherwise. **Assumption about BuildKit, not yet measured:** the gate
  fixtures `copy-heredoc` and `copy-heredoc-multi` confirm or correct it. A hand check against Docker 29.9.2 (not the gate)
  matched with `--inspect-base` once the created-directory rule of D-027 is in.
- ctrsp writes each body to a private temp file (0700 directory, removed on return, never the build context) and then runs the
  normal `COPY` code, so destination, ownership, mode and directory rules cannot drift from `COPY`.
- Refused: a total body over 16 MiB, two heredocs whose delimiters differ at most by case, a delimiter that cannot be a file name (contains `/`,
  `\`, NUL or a wildcard character), heredocs mixed with file sources, `--exclude`, `--parents` and `--from`.

### `COPY --exclude` in `ctrsp build` (Supported: gate passed 2026-12-03, D-031, D-096)

`COPY --exclude=PATTERN [--exclude=...] src... dest` for sources from the build context. Measured against Docker 29.9.2 (23
patterns, by hand, not the gate): a pattern is matched with the `.dockerignore` matcher against the path **relative to the
source directory** (so `COPY --exclude=*.log sub /d/` drops `sub/x.log` but keeps `sub/deep/y.log`, and `--exclude=sub/*.log` with
the source `sub` matches nothing); `*` does not cross `/`, `**` does; a match on a directory drops its subtree; it applies to what
a **directory** source contains, a file source (also one found by a wildcard) is copied even if a pattern names it. Several
flags add up, and the build context's `.dockerignore` still applies first. Refused: negated patterns (`!x`), a leading `/` or `./`,
`..`, empty patterns, and `--exclude` together with `--parents`, `--from`, heredocs or (not wired) `ADD`.

### COPY rules in `ctrsp build` (where it differs from Docker)

- **Destination without a trailing slash (KD-004, still a deviation).** A destination is a directory only if it ends in `/` or is `.` / `..`; a destination
  without a trailing slash is a **file path**. If that path is a directory in the base image, Docker puts the file inside it;
  ctrsp (which inspects the base by default, D-048) refuses the build with a clear error instead of producing a different image;
  with `--no-inspect-base` it cannot see the directory and writes a file path. Several sources need a directory destination, otherwise the build fails. A relative destination is resolved
  against the current `WORKDIR`. A directory source copies its contents into the destination.
- **Symlinks.** Every source is resolved with symlink evaluation and must stay inside the build context; a source that
  resolves outside (also through an intermediate component) fails. A symlink source inside the context is followed and
  copied under its own name. Symlinks found *inside* a copied directory are stored as symlinks and never followed.
- **Wildcards.** A source containing `*`, `?` or `[...]` is expanded against the build context with Go `path.Match`
  semantics, one path element at a time (`*` never crosses `/`; `[^a]` negates a class), results sorted. Every match is then
  checked like a literal source (symlink evaluation, must stay inside the context), so a wildcard that matches a symlink
  pointing outside the context fails the build. A wildcard that matches nothing is an error, and several matches need a
  destination ending in `/`. `**` is rejected (not wired yet; whether Docker's COPY wildcard semantics match is not verified here). A match that is a directory copies
  its contents, as for a literal directory source. Differences from Docker, stated plainly: the Dockerfile reference specifies Go
  `filepath.Match` rules, which is what we implement, but the result has not been compared with `docker buildx` output
  (no Docker was available when this was written); a literal file name containing `[`, `*` or `?` must be written as a class such as `[[]`; backslash escaping is not supported on any platform.
- **`.dockerignore`.** `<Dockerfile>.dockerignore` wins over `<context>/.dockerignore`, as in Docker. Matching uses the
  same library as Docker (`moby/patternmatcher`): last matching pattern wins, `!` re-includes, `**` spans directories, a
  pattern like `*.txt` only matches at the context root. Ignored files are not copied, also below a directory source and
  when a wildcard would match them. A source that is itself excluded is an error ("excluded by .dockerignore"), including
  when every wildcard match is excluded; `Dockerfile` and
  `.dockerignore` are ordinary files: they are copied by `COPY . /x` unless a pattern excludes them. If `!` re-includes a file
  inside an excluded directory, the file is copied and its parent directories are created implicitly as `root:root 0755`
  (the excluded directory entry itself is not copied, so it loses its own mode). Patterns match the path as written in the
  Dockerfile (the context path), not a symlink-resolved path. Not verified against `docker buildx`.
- **Modes** (Supported: gate passed 2026-12-03 with known difference KD-011, D-021, D-096). `--chmod` takes octal `0`-`7777`: setuid/setgid/sticky (`4755`, `2755`, `1777`)
  and `000` are written to the tar header as given; symbolic modes (`u+x`) fail with an error. The Docker rule for directories
  (D-027, measured on Docker 29.1.3 in `bench/probes/chmod-dir`): directories that COPY **creates above** the copied content
  (implicit parents, and the destination directory of a directory COPY) get `M & 0777 & ~022` with the special bits dropped, or 0755
  `root:root` (the `--chown` owner) without `--chmod`; the destination directory never takes the source directory's mode (a 0700
  source directory gives a 0755 destination). **Inside** the copied tree, files and subdirectories get exactly `M` (special bits kept,
  no umask); a single file gets exactly `M`. Existing base directories are not emitted (D-025), except with `--link` and `--parents` (below). Deviation KD-011
  (intentional): when `M & 0777 & ~022` leaves **no owner bit at all** (for example `--chmod=000`, `0007`, `0070`), the created
  directory (implicit parent or destination) stays `0755`; Docker gives that unusable mode exactly. Everything else, `0644` included,
  follows Docker. `COPY --from` handles directories by the same rule (created destination directory 0755, source owner kept) but this
  is **unverified against Docker** (the probes covered context COPY only; fixture `copy-from-dir-modes`). Without `--chmod` the **source mode
  bits are preserved** (Docker behaviour); the image therefore depends on the context's file permissions (git keeps only 644/755,
  umask applies, so digests can differ between machines). `ctrsp build --normalize-modes` stores files as 0644/0755 and directories
  as 0755 instead, so that file modes do not depend on the checkout. **Windows hosts synthesize file modes** (the exec bit is
  undetectable), so there files are always normalised to 0644/0755, flag or not. **Special bits are cleared** (D-023, KD-007): setuid,
  setgid and sticky bits on context files and directories are NOT copied into the image unless set explicitly with `--chmod`;
  this is a deliberate safety deviation from Docker, which preserves them.
- **`--chown` with names** (D-134; Supported: gate passed 2026-12-12; measured on docker buildx 0.30.1). `--chown`
  takes `user`, `user:group`, `:group` or `user:`, each part a number or a name, for COPY (any source) and ADD. Names are looked up
  in `/etc/passwd` and `/etc/group` of **the image being built**: the base plus the layers of earlier steps (a `COPY passwd /etc/`
  earlier in the same stage counts; a stage built `FROM` an earlier stage sees that stage's files). For `COPY --from`, the files of the
  stage being built are used, not those of the source. Rules, as BuildKit: a part that is all digits is a number, even if a user of that
  name exists; a user number alone gives the same number as group (`1000` = `1000:1000`); a user name alone gives that user's
  primary group from `/etc/passwd`; an empty user part is uid 0; the first matching line wins. A purely numeric `--chown` reads nothing.
  **Deliberate deviation (D-134):** Docker silently uses uid 0 for an unknown user (or a missing `/etc/passwd`), and the user's primary group for
  an unknown group; ctrsp refuses with an error that names the missing user or group, because a typo would otherwise give files owned
  by root. **Opt-in fallback:** `ctrsp build --unknown-user=<uid>` turns a user name that is not found (or a missing `/etc/passwd`)
  into that uid, and `--unknown-group=<gid>` or `--unknown-group=primary` does the same for a group (`primary`: the user's primary
  group, as Docker; for a numeric or fallback user that is the uid, as Docker). Every use prints `warning:` with the line on stderr;
  `--quiet` does not hide it. A user that falls back and has no group part gets the fallback uid as gid. Ids are 1 to 4294967294:
  0 (root) is refused, and `--unknown-group=primary` is an error where it would give gid 0 (a root user, or `:group`), so no fallback gives root ownership. Both flags are refused with `--strict`. They never change numbers
  written in the Dockerfile and never cover the errors below. ctrsp also refuses when `/etc/passwd`, `/etc/group` or `/etc` is a link (not followed). With `--no-inspect-base` a name is
  an error unless the stage's base has no layers (`scratch`): the files would have to be read from the base. Reading the files uses the
  base-layer index (D-052): a layer that holds neither file is not downloaded.
- **`--link`** (Supported: gate passed 2026-12-08; measured on docker buildx 0.30.1, 2026-12-07/08). BuildKit builds a `--link` layer on
  an empty base, so the layer holds every implicit parent and destination directory (0755, the `--chown` owner) and these **replace
  the base directories of the same name**: `COPY --link --chown=1000 a.txt /etc/x/a.txt` makes the image's `/etc` owned by 1000.
  ctrsp does the same, for COPY from the build context, a directory context, a stage or an image, heredoc sources and `ADD` (files
  and archives; an implicit directory inside an archive stays root:root). With `--chmod`, Docker's result is that of a plain COPY,
  and so is ctrsp's. **The base is not checked** for such a layer, as in Docker:
  `COPY --link a.txt /etc` replaces the directory `/etc` with a file, and a destination below a base symlink (`/var/run/x`) replaces
  the symlink with a directory; without `--link` both stop the build. The gate fixture `copy-link` covers COPY from the build context and from a stage, a heredoc and an `ADD`
  archive; COPY from a directory context or an external image and `ADD` of a file were compared with Docker by hand (probes d1, i1,
  a1, 2026-12-08), not in the gate. `--checksum` is not wired.
- **`--parents`** (Supported: gate passed 2026-12-08; measured on docker buildx 0.30.1, 2026-12-07). Each source keeps its path in the
  build context below the destination (`COPY --parents a/b/f.txt /out/` gives `/out/a/b/f.txt`); with a `/./` pivot only the part
  after it is kept (`./a/./b/f.txt` gives `/out/b/f.txt`; with two markers Docker pivots on the first). The destination is always a directory, with or without a trailing slash.
  The copied parent directories (and a copied directory itself) take the **context directory's mode**, or exactly the `--chmod`
  value, and the `--chown` owner; the destination directory follows the usual rule for created directories. **Trap, as in Docker:**
  a copied parent replaces the base directory of the same name, so `COPY --parents etc/app/conf /` with a 0700 `etc` in the
  context makes the image's `/etc` 0700. A parent shared by several sources takes the attributes of the last one. Wildcards,
  several sources and `.dockerignore` work as for COPY. Refused: a source that keeps no path (`.` or `a/./`, refused by Docker
  too), wildcards before a `/./` pivot, `--parents` with `--exclude`, `--from` or heredoc sources. KD-011 applies to the destination
  directory.
- **`WORKDIR`** (Supported: gate passed 2026-12-03, D-025, D-096) sets the image config and creates the directory like Docker: a layer with the
  directory and any missing parents as `root:root 0755`, only if the directory does not already exist in the base (an existing
  directory is never touched and no layer is added; Docker adds an empty layer there, KD-018). If a `USER` is set, Docker/BuildKit may own the new directory by that user;
  ctrsp always uses root (UNVERIFIED). Over `scratch` no base inspection is needed. Without inspection (`--no-inspect-base`)
  the layer is skipped over a real base (config only).
- **Base inspection** (D-025, default changed by D-048). **Default: every base is inspected, registry bases included**, because the
  default output must be Docker-identical (user decision D-048): WORKDIR creates its directory entry, and missing parent
  directories / the destination directory of a directory source are emitted exactly as Docker emits them. For a registry base
  this **downloads the base layers the answer needs** (worst case: all of them; each layer at most once per build, D-034) **the
  first time a machine sees them**; later builds read the local base-layer index instead (D-052, below). One
  note per build says so (`--quiet` hides it). `ctrsp build` reads the base layers' tar headers (layers built earlier in the
  same build first, then the base layers top-down, whiteouts and opaque directories honoured) to decide which directories
  exist. Reading stops as soon as all asked paths are decided; a path that exists nowhere needs the whole base once (worst case for
  a registry base: all its layers are downloaded, decompressed and scanned once, answers are remembered for the rest of the
  build). A new destination usually exists nowhere, so in practice a build with `COPY`/`ADD`/`WORKDIR` over a registry base reads
  the whole base once; a metadata-only build (`ENV`, `LABEL`, `CMD`, ...) reads nothing. On a large base without the index, this download
  is most of the build time (D-051).
  `--inspect-base` is still accepted as an explicit spelling of the default (no note), but is no longer in the help (D-073).
  **Base-layer index (D-052; Supported: gate passed 2026-12-03, D-096).** The inspection only needs each layer's listing: which paths it
  holds, whether each is a directory, its whiteouts and opaque directories. After a registry layer was read to its end, that
  listing is stored in `$CTRSP_CACHE_DIR/layer-index/v1/sha256/<layer digest>` (default: the user cache directory plus
  `ctrsp`), small (213 KB for the seven layers of python:3.12 in a local smoke run), no file contents. The key is the layer digest of the manifest, so an entry
  never goes stale and is shared by every image that contains the layer. A later build on the same machine downloads no base
  layer for inspection, and the result does not change. The first build on a machine fills the index, so it reads each base layer once; with a large
  base that first build takes noticeably longer than later ones. The first and later builds give the same digest. A damaged or unreadable index file is ignored (the layer is read again);
  a cache directory that cannot be written never fails a build. `--no-base-index` neither reads nor writes the index. The
  index is not used for local OCI-layout bases and does not avoid transfers that move layer bytes (push to another registry,
  `--layout`, `COPY --from` of a registry image). A layer that is not indexed yet is read and verified to its end even when the answer is
  found earlier, so that the next build needs nothing (a layer whose download is damaged near its end therefore fails the
  build, where `--no-base-index` might stop reading before the damage). The index is never pruned. The cache directory can be deleted; a subsequent build recreates needed indexes.
  **`--no-inspect-base` is the opt-out**: it never reads base layers, not even local ones, downloads nothing, and gives up
  Docker-identical directory entries: WORKDIR directories and implicit parent directories are then not emitted over a real base
  (the runtime creates missing parents as `root:root 0755`; KD-002, now only under this flag), and one note per build says so.
  `--inspect-base` and `--no-inspect-base` exclude each other.
- **Created directories with `--chown`/`--chmod` (D-036, D-027).** Docker applies the owner and the `--chmod` mask to the directories a COPY/ADD/heredoc creates above its content. With the default inspection (D-048) ctrsp knows which directories exist: existing ones are left alone (except with `--link` without `--chmod`, and the directories `--parents` copies), absent ones are created with the owner and mode Docker gives them. Directories created by earlier steps of the same stage (WORKDIR, parents of an earlier COPY) count as existing and are never re-emitted. `ADD --chown` of an archive is covered too. `--no-inspect-base` opts out: such directories are then `root:root 0755`, and a note says so for every step that loses an owner or mode this way.
- **Directory entries** (D-021, D-025). Missing parent directories of copied files, and the destination directory of a directory
  source, are emitted (parents `root:root 0755`, destination with the source directory's mode and owner or `--chown`/`--chmod`)
  exactly when they are absent in the base; an existing base directory's metadata is never overwritten. A file whose destination
  is an existing base directory, or any path below a base file or symlink, fails loudly. Subdirectories of a copied tree are
  emitted with their source metadata even if the base already has them. Over `scratch` nothing is looked up. **Exceptions, as in
  Docker (see `--link` and `--parents` above):** a `--link` layer without `--chmod` does not look at the base, so it replaces
  existing directories and neither check applies; the directories that `--parents` copies replace base directories of the same name.
- **`FROM scratch`** (D-025) writes `os`/`architecture` (default `linux/amd64`, or `--platform`), `WorkingDir` `/` and
  `PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin` into the config, as Docker does (to be confirmed by the gate).
- **Media types.** A new layer (context COPY, `COPY --from`, WORKDIR) uses OCI media types over an OCI base and Docker types
  otherwise, and the image is stored as OCI (manifest, config and every layer) by BOTH `--layout` and `--push` (D-026): the digest
  ctrsp prints, the one the registry serves and the one in the layout are the same. The cost: a Docker-schema2 base is
  re-described with OCI types in the pushed manifest (blobs unchanged); a registry or client without OCI support cannot use it.
- **History (D-141).** Every instruction of a stage gets one history entry with the text Docker (BuildKit) writes, for
  example `ENV A=1 B=2`, `EXPOSE [53/udp 8080/tcp]`, `COPY --chown=1:2 a.txt ./` (`--from`, `--link` and `--exclude` are not
  shown, as in Docker) or `CMD ["/bin/sh" "-c" "echo hi"]`. Settings-only instructions are marked `empty_layer`, as in Docker;
  ARGs before the first `FROM` get no entry, as in Docker; `ONBUILD` gets one, which Docker does not write (KD-019).
  Docker's comment `buildkit.dockerfile.v0` and the
  `# buildkit` suffix are not written. Instead the comment names the builder (`ctrsp v0.1.0-beta.10`) and, for COPY, ADD and
  WORKDIR, what the step added (`3 files, 1 directory, 12345 bytes`) or why it added no layer (`directory exists, no layer`).
  Because the version is in every image, **the same Dockerfile and files, built with the same ctrsp version, give the same
  digest; a new ctrsp version gives a new digest.** Layers are compressed with Go's `compress/gzip` again (D-141, replacing D-139), so a newer
  Go in a new ctrsp release can also change the compressed layers.
  Every entry's time and the config's `created` are the build epoch (`SOURCE_DATE_EPOCH`, else 1970-01-01), not the base's
  date.
- **Manifest annotations (D-141).** The base image's own manifest annotations (its version, revision, source) are not
  carried over: they describe the base, not the new image. ctrsp writes `org.opencontainers.image.base.digest` (the base
  manifest digest, following `FROM <stage>` to the external image) and, for a registry base,
  `org.opencontainers.image.base.name` (fully qualified, e.g. `docker.io/library/alpine:3.20`), plus
  `org.containersplice.dockerfile.digest` (sha256 of the Dockerfile). None of them for `scratch`. `--annotation` can
  override each of them, and an empty value removes it: `--annotation org.containersplice.dockerfile.digest=` leaves the
  Dockerfile's fingerprint out (the fingerprint does not reveal the Dockerfile, but anyone who has a copy can confirm it
  was used). For any other key an empty value is written as an empty string, as in docker buildx.
- **Go version (user, 2027-01-01).** Each ctrsp version is built with exactly one Go version, the one in `go.mod`;
  building with any other Go version is not supported (layers are compressed with Go's `compress/gzip`, so digests can
  differ).
- **Variables.** During `build`, expansion sees the selected external base's ENV,
  inherited ONBUILD ARG/ENV, and the child Dockerfile's declarations, in order.
  `check` remains offline and cannot resolve an external base's variables or triggers; for a variable that the Dockerfile does
  not define (`USER $APP_UID` on a .NET base) it warns that the build uses the base's value if there is one.

### `docker build` flags accepted by ctrsp (Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-17, D-062)

Probe: `bench/probes/cli-flags/probe.sh`, results in `bench/probes/cli-flags/results/20261117T044320Z/` (11 of 11 checks
pass: `docker load` and `docker run` of a `-o type=tar` image (now `-o type=docker`, D-082) with two tags, labels, iidfile/metadata, untagged load,
`--target` and `--target` + `--label` conformance against `docker buildx`, `-o type=oci` equal to `--layout`).

These follow `docker build` / `docker buildx build`, limited to what ctrsp can do without a daemon:

- `-t/--tag REF` (repeatable): names the image. With `--push` every tag is pushed (with `--push=REF`, REF and every tag); with `--layout` each tag is an
  index entry annotated `org.opencontainers.image.ref.name`; with `-o type=docker` each tag is a `RepoTags` entry.
- `--target NAME`: builds the stage `FROM ... AS NAME` (case-insensitive) and only the stages it needs. `check` refuses an
  unknown name.
- `--label K=V` (repeatable): sets a label on the output image; it wins over a Dockerfile `LABEL` with the same key.
- `--iidfile FILE`: the manifest digest (the one printed on stdout), without a newline. Note: classic `docker build`
  writes the config digest (image ID) here; ctrsp writes the manifest digest, like buildx with `--push`. The config
  digest is in `--metadata-file`. After `docker load` of a `-o type=docker` file, Docker's image ID matches neither: Docker
  29 with the containerd image store writes its own Docker-format manifest on load (probe 2026-11-17). Refer to a loaded
  image by its `-t` name.
- `--metadata-file FILE`: JSON with `containerimage.digest`, `containerimage.config.digest` and `image.name`.
- `-o/--output type=docker,dest=FILE`: a tarball for `docker load -i FILE`. Until D-082 `type=tar` was accepted for this;
  it is now the filesystem export below, as in buildx.
  `-o type=oci,dest=DIR` is the same as `--layout DIR`. `-o type=registry` is `--push`, and `-o type=registry,name=REF` is
  `--push=REF` (D-074). `type=local` and `type=tar` are the filesystem exports of D-082, see "Filesystem exports and
  annotations" below. `name=` together with `-t` is refused: docker buildx then pushes only the `-t` names and ignores
  `name=` (checked 2026-11-18, probe T16b); use `--push=REF -t ...` to push to all of them. Other types (`local`, `image`, `cacheonly`) and other keys are refused. With two or more tags, the order of `RepoTags` in the tarball is not fixed, so the tar file bytes may differ
  between runs; the image digest does not.

Exactly one output is required: `--layout`, `--push` or `-o`.

### Command line (D-073, D-074; Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-18)

Probe: `bench/probes/cli-flags/probe.sh` T10-T19, results in `bench/probes/cli-flags/results/20261118T184650Z/` (26 of 26
pass, run on a Linux test machine). The same arguments were given to `docker buildx build` and `ctrsp build`, and the images
compared (conformance PASS): context first, no `-f` with a different Dockerfile in the working directory, `-f -`,
`--file` outside the context, `--pull --no-cache --progress=plain`, `-q`. Pushing with `-t A -t B --push` and
`-o type=registry,name=REF` works with both tools; the ctrsp image runs with `docker run`. The first run
(`20261118T183732Z/`, 21 of 22) found that buildx refuses `-q` with `--progress=plain`; ctrsp now does the same (run 2,
`20261118T183841Z/`, 23 of 23). Run 3 adds T16b (`-o type=registry,name=` with `-t`) and counts a Docker failure in
T15/T16 as FAIL.

- `ctrsp build [flags] [CONTEXT]`: the build context is a positional argument, as in `docker build`, and flags may come
  before or after it (`ctrsp build . -t x --push`); after `--` everything is the context. `-C DIR` is the same as the
  argument (both together must name the same directory). With a context and no `-f`, the Dockerfile is
  `CONTEXT/Dockerfile`, as in Docker. Without a context, the Dockerfile is `./Dockerfile` (or `-f`) and the context is
  its directory (Docker requires a context). A context from stdin (`ctrsp build -`) is refused.
- `-f/--file FILE`; `-f -` reads the Dockerfile from stdin. `build` then needs the CONTEXT, and only
  `CONTEXT/.dockerignore` applies. Errors name the file `stdin`.
- `--push` is a boolean, as in buildx: it pushes to every `-t` name, and without `-t` it is an error. `--push=REF`
  (with `=`) also names the destination itself; `--push=true/false/1/0` are booleans, `--push=` is an error. The old form `--push REF` (with a space) no longer works: REF becomes
  the CONTEXT argument, and the error says to write `--push=REF`.
- `--onbuild apply|env|ignore` chooses what happens to inherited ONBUILD triggers (docs/ONBUILD.md); the older
  `--ignore-onbuild` and `--ignore-onbuild-without-env` are still accepted but no longer in the help.
- `-q` is `--quiet` (notes hidden; the digest is still printed, as Docker prints the image ID). `--progress
  auto|plain|tty|rawjson|quiet` is accepted (ctrsp has no progress display); `quiet` is `--quiet`, and `-q` with
  `plain`, `tty` or `rawjson` is refused, as buildx does.
- `--load` is refused with exit code 2: there is no daemon to load into. Use `-o type=docker,dest=FILE` and
  `docker load -i FILE`, or `-t REF --push` and `docker pull`.
- Accepted with no effect, checked against Docker (D-077, probe T20-T24, `results/20261118T230643Z/`, 31 of 31); the next three items are those flags.
- `--provenance=false` and `--sbom=false` are accepted. `--sbom` with any other value and `--attest` are refused with
  exit code 2. `--provenance=true` writes SLSA provenance since D-088 (see "Provenance" below).
- `--network`, `--add-host`, `--shm-size`, `--ulimit`, `--cgroup-parent`, `--security-opt`, `--allow`: they only affect
  `RUN`. `--cache-from`, `--cache-to`: there is no build cache, so nothing is imported or exported. `--builder`: there
  are no builders. A build that uses any of these prints one note naming them (`-q` hides it).
- `--rm`, `--force-rm`, `--compress`, `--no-cache-filter`: what they ask for already holds; no note.
- `--check` and `--call=check` validate the Dockerfile as `ctrsp check` does and build nothing (output flags are ignored,
  with a note, but they are still checked first, so `--check --push` without `-t` is an error); `--call=build` is the
  default, `--check --call=build` and other `--call` values are refused. Docker's `--check` runs its own style
  lint rules instead; the two checks find different things.
- `--pull` and `--no-cache` are accepted so that `docker build` command lines work, and change nothing: ctrsp keeps no images and no
  build cache, and every build resolves its bases in the registry (the base-layer index of D-052 only stores layer
  listings, keyed by digest).
- `--secret`, `--ssh` and `--build-context` are refused with exit code 2: secrets and SSH are only usable by `RUN`, and named
  contexts are not supported.
- Order of usage errors: the flags, the context and the push targets are checked before the Dockerfile is read (exit
  2, as Docker checks the context first); a missing or conflicting output is reported after parsing, so a Dockerfile
  syntax error (exit 1) wins over it, as before.
- `check` takes only `-f/--file`, `--build-arg`, `--target`, `--platform` and `--strict`. Build flags and a CONTEXT are
  refused with exit code 2 instead of being ignored.
- `ctrsp version` (or `--version`) prints the version, the commit, the Go version and platform, and the
  go-containerregistry version. Built inside a git worktree, Go stamps the commit of the main checkout instead (it only
  recognises a `.git` directory); build with `-ldflags "-X main.commit=$(git describe --always --dirty --abbrev=40)"`
  there (`-dirty` marks a modified tree). `ctrsp <command> -h` and `ctrsp help <command>` print the flags of one command.
- `ctrsp version --check` (D-140) also reads the latest release from `https://get.beta.containersplice.org/ctrsp/latest`
  and says whether this version is up to date, newer, or a development build. It is the only time ctrsp asks for that
  file: a plain GET with the user agent `ctrsp`, no install ID, no version and nothing about the build (the host logs
  the request with the IP address, docs/privacy.md); redirects are refused; `ctrsp version` without
  `--check` and every build make no such request. Exit code 1 (and nothing printed after the version text) when the host
  cannot be reached or does not return a version.
- Environment: `CTRSP_CACHE_DIR`, `SOURCE_DATE_EPOCH`, `CTRSP_ADD_MAX_BYTES`, `CTRSP_FETCH_CACHE_MAX_LAYER_BYTES`,
  `CTRSP_FETCH_CACHE_MAX_TOTAL_BYTES`.

### Registry login: `ctrsp login`

`ctrsp login REGISTRY -u USER --password-stdin` checks the user name and the password (read from stdin, never from the
command line, never printed) against the registry and saves them exactly as `docker login` does: in
`$DOCKER_CONFIG/config.json` (default `~/.docker/config.json`, mode 0600), or in the credential helper named there
(`credsStore`, `credHelpers`). The file has the same format as the one `docker login` writes, so ctrsp, `docker`,
`buildx` and `crane` share logins in both directions. Nothing is saved when the registry rejects the login (exit 1).
`ctrsp logout REGISTRY` removes the login. Docker Hub (`docker.io`, `index.docker.io`, `registry-1.docker.io`) is saved
under the same key as docker uses for it (the `index.docker.io` v1 address). ctrsp has no account of its own and no browser or SSO login; an
account is created on the registry's website. Without credentials a push to a private registry fails with
`401 Unauthorized`. Tested on 2026-12-02 against AWS ECR (`bench/login/ecr.sh`): logins made by ctrsp, docker and crane
each work for `ctrsp build --push`, `crane` and `docker pull`.

```
# Docker Hub: use an access token (Account settings, Personal access tokens), not the password
echo "$TOKEN" | ctrsp login docker.io -u USER --password-stdin
ctrsp build -t docker.io/USER/myapp:1.0 --push .

# AWS ECR: create the repository once (ECR does not create it on push), then log in; the token lasts 12 hours
aws ecr create-repository --repository-name myapp --region us-east-1
aws ecr get-login-password --region us-east-1 | ctrsp login ACCOUNT.dkr.ecr.us-east-1.amazonaws.com -u AWS --password-stdin
ctrsp build -t ACCOUNT.dkr.ecr.us-east-1.amazonaws.com/myapp:1.0 --push .

# GitHub Container Registry: a token with the write:packages scope
echo "$TOKEN" | ctrsp login ghcr.io -u USER --password-stdin
ctrsp build -t ghcr.io/USER/myapp:1.0 --push .

ctrsp logout ghcr.io
```

`docker login` and `crane auth login` keep working instead of `ctrsp login`.

- **No expiry for ECR (CI, servers):** install Amazon's credential helper (`sudo apt install
  amazon-ecr-credential-helper`, binary `docker-credential-ecr-login`) and add
  `{ "credHelpers": { "ACCOUNT.dkr.ecr.us-east-1.amazonaws.com": "ecr-login" } }` to `config.json`. It then uses the
  normal AWS credentials or the machine's IAM role on every pull and push; no login step. Tested on 2026-12-02.
- **macOS and Windows:** Docker Desktop stores credentials in the system keychain (`"credsStore": "desktop"`); ctrsp
  uses them through the same helper binary, which Docker Desktop installs.
- **Another credentials file:** set `DOCKER_CONFIG=/path/to/dir` (the directory that holds `config.json`).
- **Into Docker's local image store** instead of a registry: `-o type=docker,dest=FILE`, then `docker load -i FILE`
  (`--load` is refused: ctrsp has no daemon). `-o type=tar` is not this: as in buildx it writes the image's files, not an image.

### Filesystem exports and annotations (D-082; Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-18)

Probe: `bench/probes/cli-flags/probe.sh` T25-T29, results in `bench/probes/cli-flags/results/20261118T232445Z/` (37 of 37,
run on a Linux test machine, after the review fixes; hard links compared too). The exports of both tools were compared entry by entry with `bench/probes/cli-flags/fscompare.py`
(type, mode with special bits, content, link target; not times and owners): 518 of 518 entries equal on the alpine
fixture, for one platform and for two.

- `-o type=local,dest=DIR` writes the image's merged filesystem (all layers, whiteouts applied) into DIR, and
  `-o type=tar,dest=FILE` writes the same entries as one tar file. No image is written; `-t` names are not used (a
  note says so). With several `--platform` values each platform gets its own directory (`linux_amd64/`,
  `linux_arm64_v8/`), and, as buildx does, every absolute symlink target is put under it (`/bin/busybox` becomes
  `/linux_amd64/bin/busybox`); relative targets are kept. Found by the probe (run `20261118T231636Z`, 35 of 36).
- Files written to a directory belong to the user running ctrsp (as with the docker CLI); modes, special bits included,
  and modification times come from the image. Run as root (common in CI), the export therefore creates setuid-root
  files where the image has setuid files, as the docker CLI does. `--annotation` needs an OCI image output and is refused
  with `type=local`, `tar` and `docker`; `--metadata-file` names no images for a filesystem export. Device nodes and FIFOs are not written (a note gives their number). An
  existing DIR is written into: files are replaced, a directory where the image has a file is an error, and a
  read-only directory is made writable while it is filled and gets its mode back. All writes go
  through Go's `os.Root`, so neither the image nor a symlink already in DIR can make ctrsp write outside DIR.
- On a Windows host, `type=local` cannot reproduce a Linux filesystem: Windows has no Unix mode bits, and creating a
  symlink needs the "Create symbolic links" privilege (or Developer Mode), without which the export stops at the first
  symlink. `type=tar` has neither limit and is the export to use on Windows. Checked on the Windows CI machine
  2026-11-22; the Unix-mode and symlink tests are skipped there.
- `--annotation KEY=VALUE` (repeatable) adds an OCI annotation to the image manifest; `manifest:KEY=VALUE` is the same,
  `index:KEY=VALUE` annotates the image index of a multi-platform build (refused for one platform: there is no index),
  `manifest,index:` both. Descriptor annotations (`manifest-descriptor:`, `index-descriptor:`) and platform-qualified
  types (`manifest[linux/amd64]:`) are refused. Checked: both tools' pushed manifests and indexes carry the annotations.

### Named build contexts: `--build-context` (D-086; Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-19)

Probe: `bench/probes/cli-flags/probe.sh` T30-T38, run on a Linux test machine (conformance PASS for every case). On the final code:
run `20261119T042523Z` passes everything except T37, whose first version could not succeed in Docker (that failure showed
the case rule below); run `20261119T042615Z`, with T37 fixed, passes everything except T36, which hit Docker Hub's
pull rate limit (T36 passed in the two runs before it). Run `20261119T041757Z` found the `WorkingDir` rule below.

`--build-context NAME=VALUE` (repeatable, `build` and `check`) gives a name to an extra source:

- VALUE is a local directory (relative to the working directory, not to the build context), `docker-image://REF` or
  `oci-layout://DIR[@sha256:...]`. URLs and git sources are refused (they would fetch at build time; download the files
  and give a directory), and so is `target:` (a `docker buildx bake` feature). NAME must be a lower-case image reference,
  as in BuildKit (probe T38: an upper-case name is refused by both tools).
- `FROM NAME` and `COPY --from=NAME` use it. Names match as normalised image references: `--build-context
  alpine:3.20=...` replaces `FROM docker.io/library/alpine:3.20`. A context **replaces a stage of the same name**, for
  `FROM` and `COPY --from`, as BuildKit does. Case: a value that names an earlier stage in any case (`COPY
  --from=Builder` for `AS builder`) uses the context that replaces that stage; otherwise a context matches only the value
  as written (probe T37 for the stage case). So `COPY --from=OTH` with a context `oth` and no such stage is an error in
  ctrsp (test `TestBuildContextDirectory`); BuildKit errors there too, seen in a hand-run experiment, not yet in the probe.
- A directory context in `COPY --from` is copied like the build context, with the directory's own `.dockerignore`;
  source paths are relative to the directory, `/` meaning its root, and cannot leave it. `FROM <directory>` starts from an
  empty image plus one layer with the directory's files. BuildKit sets `WorkingDir` `/` for that image, except when the
  context replaces a stage of the same name, where it leaves it unset; ctrsp does the same.
- An image context is opened like a `FROM` image (registry or OCI layout, the build's platform); `FROM NAME` behaves as
  `FROM <that image>` (ONBUILD, ENV, base inspection, `--strict`). `COPY --from=NAME` reads its merged filesystem. With
  `--strict` an image context must be pinned by digest, also when only `COPY --from` reads it.
- A context that no `FROM` or `COPY --from` uses gets a warning. Plain `COPY --from=<image>` without a context works
  too since D-090.

### Provenance: `--provenance` (D-088; Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-19)

Probe: `bench/probes/cli-flags/probe.sh` T40-T45, results in `bench/probes/cli-flags/results/20261119T123138Z/` (55 of 55,
run on a Linux test machine, with a local registry and no Docker Hub pulls).

- `--provenance`, `--provenance=true` and `--provenance=mode=min` attach an SLSA provenance v1 statement (in-toto
  Statement v1) to every image; `mode=max` also records the build args (`build-arg:K`) and the Dockerfile's digest;
  `version=v1` is accepted. **Off by default.** buildx adds `mode=min` by default when its builder supports
  attestations (and `BUILDX_NO_DEFAULT_ATTESTATIONS` is not set); ctrsp does not, because that would turn every
  single-platform output into an index and change its digest.
- The layout is buildx's (probe T41, compared field by field): the output is an image index (also for one platform)
  holding each image and, after it, its attestation manifest (`artifactType`
  `application/vnd.docker.attestation.manifest.v1+json`, the OCI empty config, one `application/vnd.in-toto+json`
  layer annotated `in-toto.io/predicate-type`, `subject` = the image), with platform `unknown/unknown` and the
  annotations `vnd.docker.reference.type=attestation-manifest` and `vnd.docker.reference.digest`. `docker buildx
  imagetools inspect --format '{{json .Provenance}}'` reads it (T40, T44); `docker pull` of such an image works (T43).
  stdout, `--iidfile` and `containerimage.digest` give the index digest.
- Package URLs (subjects and dependencies) are exactly those of BuildKit's `util/purl.RefToPURL` (v0.34.1, the code
  buildx 0.30.1 runs; unit test `TestRefToPURLAsBuildKit` holds its output for 12 references and 4 platforms): Docker
  Hub repositories in their familiar form (`pkg:docker/alpine@3.20`, `pkg:docker/user/app@1`), other registries in
  full (`pkg:docker/ghcr.io/org/img@v1`), `@latest` for a reference without tag, and the platform normalised
  (`linux/arm64`, not `linux/arm64/v8`; `linux/arm/v7` for arm without a variant). The probe cannot show the Docker
  Hub forms (it uses a local registry only).
- The statement: one subject per image name (`pkg:docker/<repo>@<tag>?platform=...`, none without names, as buildx);
  `resolvedDependencies` lists the external images the output stage was built from (FROM bases and image contexts), as
  buildx records them (T42 single image, T42m a multi-platform base by tag, by digest and by tag@digest): the digest is
  what the reference resolved to, so the **index** digest for a multi-platform base; the URI is
  `pkg:docker/<name>[@<tag>]?[digest=sha256:...&]platform=...`, with `@<tag>` unless the reference is a bare digest
  and `digest=` when it has a digest. An OCI layout base is `oci-layout:<directory name>?digest=...`. Every registry reference is
  resolved once per build (keyed by the normalised reference, so `alpine` and `docker.io/library/alpine:latest` are
  one): a later read of the same reference uses the digest of the first, so a tag that moves during
  the build cannot give two images (true for all builds, not only with `--provenance`). `buildType`
  (`https://containersplice.org/provenance/ctrsp-build/v1`) and `builder.id` (`https://containersplice.org/ctrsp`) are
  ctrsp's own, never BuildKit's; `internalParameters` hold the target platform and the ctrsp version and commit.
- **Repeatable:** no timestamps and no invocation id, so identical inputs give an identical statement and index
  digest (tested in T45: ctrsp twice gives one digest; buildx gives a new one every time because of `startedOn`/`finishedOn`).
- Refused: with `-o type=docker` (it cannot hold an index; buildx refuses too) and with `-o type=local`/`tar`, where
  buildx writes a `provenance.json` next to the files whose subjects are the files (not supported yet). `--sbom` stays
  refused. Directory contexts and the build context are not listed as dependencies (buildx does not list local sources
  either).

### Multi-platform builds: `--platform a,b` (Supported: checked against Docker 29.1.3 / buildx 0.30.1, probe 2026-11-17, D-064)

Probe: `bench/probes/multi-platform/probe.sh`, results in `bench/probes/multi-platform/results/20261117T054454Z/` (6 of 6
pass: OCI index with both platforms, conformance PASS for linux/amd64 and linux/arm64 against `docker buildx
--platform linux/amd64,linux/arm64`, `docker pull --platform` gives the right architecture, `docker run` of amd64). The
first run (`20261117T054010Z/`) had one FAIL caused by the probe itself, kept as evidence.

`ctrsp build --platform linux/amd64,linux/arm64 ...` runs the whole build once per platform and writes one OCI image
index with one image per platform, in the order given:

- Each build selects the matching child of a multi-arch base (`FROM alpine:3.20` gives the arm64 alpine for
  `linux/arm64`), and `FROM scratch` gets that `os`/`architecture`. A base without that platform is an error naming it.
- `TARGETPLATFORM`/`TARGETARCH`/... are set per platform. So are `BUILDPLATFORM`/`BUILDARCH`/...: ctrsp sets them to the
  same value as the target (as for a single `--platform`), while BuildKit sets them to the builder's own platform. A
  `FROM --platform=$BUILDPLATFORM` stage therefore uses each target's base in ctrsp. With no `RUN` this rarely changes
  the output, but it can.
- The index descriptor of each image carries the platform read from that image's config.
- Outputs: `--layout` (and `-o type=oci`) and `--push`. `-o type=docker` is refused for several platforms, because a
  `docker load` tarball holds one image per name.
- stdout, `--iidfile` and `containerimage.digest` in `--metadata-file` give the index digest. There is no single config,
  so `containerimage.config.digest` is left out, as buildx does.
- `--label` applies to every platform's image; `-t` names the index.
- No emulation is involved: there is no `RUN`, so building arm64 on an amd64 machine is the same file work as amd64.
- Byte-level difference from buildx: each image entry in the index carries `artifactType` (the config media type), as
  go-containerregistry writes OCI 1.1 descriptors; buildx leaves it out. Docker pulls such an index normally (probe M3).

## Why there is no RUN

ContainerSplice builds an image by editing files and adding layers. It never starts a container, runs a shell, installs
packages or touches the network at build time. So a build does not change
because a package server published a new version, and no build script runs.

When `ctrsp` meets a `RUN` it fails with its location and this advice (heredoc and `--mount` forms get a variant):

```
Dockerfile:3:1: RUN is not supported: the command would have to be executed
  hint: ContainerSplice builds images from files only: it never executes code, so there is no shell, no package
  install and no network at build time. Do the work RUN would do once, outside ContainerSplice: bake it into a golden
  base image (built with docker/buildah, pinned by digest in FROM), or use a real builder (docker buildx, buildah)
  for that step, then use ContainerSplice to add your files, ENV and metadata on top
```

What to do instead:

1. **Golden image.** Run the installs once in a normal build, push the result, and `FROM your/golden@sha256:...`.
   Rebuild the golden image on your own schedule; ContainerSplice builds on top of it only add files and metadata.
2. **Multi-stage in a real builder.** Compile or install in Docker/BuildKit, then use ContainerSplice for the
   file-only final stage.
3. **Replace the command by files.** Many `RUN` lines only write a file, create a directory or set permissions:
   use `COPY <<EOF`, `COPY --chmod`, `WORKDIR` (creates the directory) and `COPY --chown`.

## Errors

Every diagnostic is `file:line:column: message`, with an optional `hint:` line. In Go they are
`dockerfile.ErrorList` of `*dockerfile.ClassifiedError`; `Class` is one of `syntax`, `run-not-supported`, `rejected`,
`planned-not-in-v1`, `semantic`, `policy`. The parser reports every problem it finds, not only the first.
Columns point at the instruction keyword (BuildKit does not expose finer positions).
