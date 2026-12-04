# env-label-user
Covers: `ARG` default, `ENV` (multi-pair, quoted, ARG expansion), `LABEL`, numeric `USER uid:gid`. No layer is produced.
Size class: small
Known differences from Docker: none expected. Base-image ENV (PATH) is not visible to ctrsp's variable expansion; not used here. Named users are not resolved by either tool at build time.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
