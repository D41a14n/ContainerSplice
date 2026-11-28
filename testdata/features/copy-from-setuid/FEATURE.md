# copy-from-setuid
Covers: a file with mode 4755 (setuid) created in stage 1 with `COPY --chmod=4755`, then `COPY --from` in stage 2. The expected result is that the setuid bit survives in the final image (ctrsp keeps special bits of a source stage, D-024/KD-008; believed to match BuildKit, unverified until the gate run, which compares `fs.diff:/usr/local/bin/tool:mode`).
Size class: small
Known differences from Docker: none known. Gate: pending (Experimental); never compared with `docker buildx`. `--chmod=4755` with `COPY` from the context is the copy-chmod-special feature.
