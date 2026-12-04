# copy-chmod-dir-source
Covers: `COPY --chmod=0644 dirsrc /data/dirsrc` where `dirsrc` is a directory with mode 0700 holding a subdirectory `sub` (mode 0750), plain files, and an executable file (0755, set by gen.sh).
Size class: small
Known differences from Docker: none known. D-027 implements the rule measured in bench/probes/chmod-dir: the created `/data` and `/data/dirsrc` get `0644 & 0777 & ~022 = 0644`, everything inside exactly 0644 (the KD-011 floor does not apply: owner bits remain).
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (gated 2026-12-03 in default mode).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
