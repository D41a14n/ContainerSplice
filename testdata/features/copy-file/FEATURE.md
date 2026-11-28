# copy-file
Covers: `COPY file /abs/file`, `COPY file /abs/bin/file` (implicit parent dirs), `COPY file /dir/` (trailing slash), exec-bit source (0755) and 0600 source.
Size class: small
Known differences from Docker: none known. KD-001 (file modes, D-019) is fixed by D-021 and KD-002 (implicit parents `/opt/bin`, `/opt/dir`) by D-025; both are predictions until the gate re-run. Only 0600 and 0755 are tested.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; Gate: pending for the default mode).
