# copy-multi-source
Covers: several file sources into a directory destination, and a file plus a directory source (contents of d/ flattened into the destination).
Size class: small
Known differences from Docker: none known. KD-002 (destination directories `/opt/multi`, `/opt/mixed`) was fixed by D-025 (prediction: no diff), gate re-run pending.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; (gated 2026-12-03 in default mode).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
