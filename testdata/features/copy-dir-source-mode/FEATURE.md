# copy-dir-source-mode
Covers: `COPY d /data/d` WITHOUT --chmod where the source directory `d` has mode 0700 and holds a subdirectory `sub` with mode 0750 (set by gen.sh). Expected (D-027, measured on Docker in bench/probes/chmod-dir, rule 3): the created `/data` and `/data/d` are 0755 root:root, the source directory mode 0700 is NOT taken, `/data/d/sub` keeps 0750, files keep their modes.
Size class: small
Known differences from Docker: none known. Gated 2026-12-03 (conformance with `--inspect-base`; since D-048 the default mode inspects the registry base and must emit `/data` and `/data/d` as well).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
