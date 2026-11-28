# workdir-relative
Covers: absolute then relative `WORKDIR` (config WorkingDir = /app/sub), `COPY` into `.` and into a relative directory.
Size class: small
Known differences from Docker: none known. KD-002 was fixed by D-025: every WORKDIR directory gets an entry in its own layer, as Docker; prediction until the gate re-run. Layer counts are not part of conformance.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; Gate: pending for the default mode).
