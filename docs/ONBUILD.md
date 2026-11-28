# ONBUILD support

Status: Supported. Gate passed on 2026-11-12 (D-051, see [the gate](FEATURE-GATE.md)):
inherited-trigger probe 6 of 6; conformance PASS for five fixtures in the default mode
(four without any difference from Docker, `env-base-no-path` with the declared
deviation KD-009). The limitations below remain.

`ONBUILD` stores an instruction in image configuration for a later build. When
the image is used as a base, ContainerSplice applies supported inherited triggers
in order before the child Dockerfile's instructions. The consumed triggers are
cleared; only newly authored ONBUILD instructions are stored for the next build.

## Default behavior

Supported non-executing instructions use the existing parser and build handlers:
ARG, ENV, LABEL, USER, EXPOSE, VOLUME, STOPSIGNAL, CMD, ENTRYPOINT, SHELL,
HEALTHCHECK, WORKDIR, COPY and local ADD. Existing limitations on flags, source
types, ownership and base inspection still apply. In particular, remote ADD,
external-image COPY --from, COPY --parents and HEALTHCHECK --start-interval are
not enabled by putting them inside ONBUILD. Unsupported forms fail explicitly.

Inherited RUN is a hard error by default, including shell, exec, heredoc and
mount forms. Authored RUN and ONBUILD RUN always remain rejected, including when
either skip flag is supplied. FROM, MAINTAINER and nested ONBUILD are forbidden
as triggers under Docker's rules.

The whole inherited list is parsed and checked before image assembly starts.
There is no output image if an instruction is unsupported; later file/context
validation may still fail during assembly and temporary layers are cleaned up.
Skipping triggers changes the base author's intended recipe.

## Explicit skip modes

| Flags | Behavior |
|---|---|
| None | Apply supported inherited triggers; reject RUN and unsupported forms |
| `--onbuild=ignore` | Discard all inherited triggers, including ENV |
| `--onbuild=env` | Apply inherited ENV triggers; discard every other inherited trigger |

`--onbuild=apply` is the default (D-073). The older spellings `--ignore-onbuild` (= `ignore`) and
`--ignore-onbuild-without-env` (= `env`) are still accepted; only one of the three flags may be given. They apply only to `build`. Every discarded
trigger is listed in a warning explaining that behavior may change. `--quiet`
does not hide those warnings. Consumed and discarded inherited triggers are both
removed from output configuration, preventing unexpected execution downstream.

For example, Netdata's pending `ENV NETDATA_OFFICIAL_IMAGE=false` is applied by
default and in ENV-only mode. Ignoring all triggers preserves whatever value the
base already had; a customized image might then remain incorrectly marked official.

## Expansion, context and image identity

Inherited ENV and ARG participate in expansion of later triggers and child
instructions. COPY/ADD read the CHILD build context and apply its ignore rules.
Inherited COPY --from can reference an earlier stage; those dependencies are
included before the image is assembled. The base's environment, working directory
and shell are read from configuration, which does not download file layers.
Parents built from scratch also seed the parser with the image engine's own
per-stage platform defaults, so inherited ENV sees Linux's default PATH while
Windows scratch does not acquire a Linux PATH.

The builder opens and retains the exact external image used for metadata parsing,
then reuses that image for assembly. It does not inspect a tag and independently
reopen it for building. This is not a substitute for digest pinning across builds.

An offline preliminary parse discovers the needed stages. Metadata-aware parsing
repeats from the original source if inherited triggers add stage dependencies.
If offline expansion is already invalid, dependency discovery is conservative and
may read extra base configurations before the final parse reports an error.
Ordinary valid unused external stages are not fetched.

`ctrsp check` remains an offline syntax/policy check. It can process triggers
authored in earlier stages of the same file but does not inspect external base
images or certify their inherited triggers. `build` performs that inspection.

## Validation

Parser tests cover inherited variables/ARGs, raw authored triggers, malformed
lists, RUN rejection, skip warnings and trigger dependencies. CLI tests use
local OCI bases and an in-process HTTP guard to cover child-context copying,
base shell/working directory, trigger consumption, both skip modes, and an unused
external base. A fixture for the Docker comparison is in
`testdata/features/onbuild-env/`; `onbuild-files-metadata/` covers every supported
trigger kind plus child-context and stage copying. The feature gate passed on
2026-11-12 (D-051); the fixtures use alpine and scratch bases only.
