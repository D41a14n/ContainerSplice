# copy-chmod
Covers: `COPY --chmod=0600|0755|0644 file dest`, file sources only (a directory source with --chmod is not wired in ctrsp).
Size class: small
Known differences from Docker: none expected for files. Not covered (ctrsp rejects): 000, setuid/setgid/sticky, --chmod on directories.
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (gated 2026-12-03 in default mode).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
