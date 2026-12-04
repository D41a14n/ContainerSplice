# copy-from-setuid
Covers: a file with mode 4755 (setuid) created in stage 1 with `COPY --chmod=4755`, then `COPY --from` in stage 2. The expected result is that the setuid bit survives in the final image (ctrsp keeps special bits of a source stage, D-024/KD-008; believed to match BuildKit, unverified until the gate run, which compares `fs.diff:/usr/local/bin/tool:mode`).
Size class: small
Known differences from Docker: none known. gated 2026-12-03: compared with `docker buildx`, conformance PASS. `--chmod=4755` with `COPY` from the context is the copy-chmod-special feature.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
