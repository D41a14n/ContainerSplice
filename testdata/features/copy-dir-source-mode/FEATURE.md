# copy-dir-source-mode
Covers: `COPY d /data/d` WITHOUT --chmod where the source directory `d` has mode 0700 and holds a subdirectory `sub` with mode 0750 (set by gen.sh). Expected (D-027, measured on Docker in bench/probes/chmod-dir, rule 3): the created `/data` and `/data/d` are 0755 root:root, the source directory mode 0700 is NOT taken, `/data/d/sub` keeps 0750, files keep their modes.
Size class: small
Known differences from Docker: none known. Gate: pending (conformance with `--inspect-base`; since D-048 the default mode inspects the registry base and must emit `/data` and `/data/d` as well).
