# copy-multi-source
Covers: several file sources into a directory destination, and a file plus a directory source (contents of d/ flattened into the destination).
Size class: small
Known differences from Docker: none known. KD-002 (destination directories `/opt/multi`, `/opt/mixed`) was fixed by D-025 (prediction: no diff), gate re-run pending.
Not yet run through the gate (added after the first AWS run, Gate: pending): the first result is a finding either way.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; Gate: pending for the default mode).
