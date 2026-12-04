# copy-symlinked-source-dir
Covers: a symlink to a DIRECTORY as the COPY source (`COPY dirlink /opt/dl/` and `COPY dirlink/ /opt/dl2/`). ctrsp resolves the symlink inside the context and copies the directory's contents (docs/language.md).
Size class: small
Known differences from Docker: none declared; whether BuildKit copies the link target's contents or the link itself is UNVERIFIED, this fixture decides it.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
