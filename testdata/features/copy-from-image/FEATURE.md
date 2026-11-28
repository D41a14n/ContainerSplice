# copy-from-image
Covers: `COPY --from=<external image>` (D-090): a single file, a directory with `--chown`, and a binary from the pinned alpine image, over the same alpine base. The image is read through its merged filesystem view, as for `COPY --from=<stage>`, with the build's platform.
Size class: small
Known differences from Docker: none claimed; mtimes follow the D-024 rule for `COPY --from` (as multistage-copy-from).
Not covered: wildcards in `COPY --from` (refused), a multi-platform source (covered by the Go test `TestCopyFromImage`).
The gate harness rewrites `--from=<base>@<digest>` to the local mirror, as it does for FROM lines.
