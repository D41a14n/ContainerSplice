# copy-parents
Covers: `COPY --parents` from the build context. The context directories a (0750) and a/b (0700, set by gen.sh) are copied with
their modes (p1); a `/./` pivot keeps only the part after it (p2); `--chown` with `--chmod` makes every copied parent exactly
that mode and owner (p3); a wildcard and a second source share the destination, and `--chown` alone keeps the context modes (p4); a
directory source keeps its own mode, and `.dockerignore` (a/b/skip.txt) applies (p5); a destination without a trailing slash is still
a directory (p6: /p6/f2.txt/a/b/c/f2.txt). Two `/./` markers pivot on the first (p7: /p7/b/c/f1.txt). A parent shared by two sources takes the attributes of
the last one (p8: /p8/s is 0750 from q/s, not 0700 from p/s); both cases come from the review of PR #249. Measured on docker buildx 0.30.1 (probes q1-q9, 2026-12-07).
Size class: small
Known differences from Docker: none expected. Not covered: `--chmod` values with no owner bits (KD-011: the created destination
directory stays 0755, Docker makes it unusable), `--parents` with `--exclude`, `--from` or heredocs (refused).
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
