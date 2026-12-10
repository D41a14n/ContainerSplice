# copy-parents-base-dir
Covers: `COPY --parents etc/app/conf /` where the base already has /etc (0755). Docker copies the context directory etc (0700, set by
gen.sh) over it, so the image's /etc becomes 0700; ctrsp does the same on purpose (conformance). This is a trap for users: the
documentation warns about it.
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
