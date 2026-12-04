# copy-from-image
Covers: `COPY --from=<external image>` (D-090): a single file, a directory with `--chown`, and a binary from the pinned alpine image, over the same alpine base. The image is read through its merged filesystem view, as for `COPY --from=<stage>`, with the build's platform.
Size class: small
Known differences from Docker: none claimed; mtimes follow the D-024 rule for `COPY --from` (as multistage-copy-from).
Not covered: wildcards in `COPY --from` (refused), a multi-platform source (covered by the Go test `TestCopyFromImage`).
The gate harness rewrites `--from=<base>@<digest>` to the local mirror, as it does for FROM lines.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
