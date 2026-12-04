# from-scratch
Covers: `FROM scratch` + one COPY + exec-form CMD. No base image, so no pull for either tool.
Size class: small
Known differences from Docker: none known. KD-005 (architecture/os) and KD-006 (WorkingDir "/" and the default PATH) were fixed by D-025 (ctrsp writes linux/amd64, or the --platform value, WorkingDir "/" and PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin); predictions until the gate re-run.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
