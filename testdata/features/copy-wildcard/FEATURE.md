# copy-wildcard
Covers: `COPY a*.txt /opt/w/` (wildcard expanded in the context, several matches into a directory). `**` is rejected by ctrsp and not covered.
Size class: small
Known differences from Docker: none known; docs/language.md says the wildcard result was never compared with docker buildx, so this fixture is the first comparison.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
