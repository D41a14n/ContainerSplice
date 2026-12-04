# shell
Covers: `SHELL` (config Shell) followed by a shell-form CMD, which Docker records as ["/bin/bash","-c","echo hi"]. No layer.
Size class: small
Known differences from Docker: none known.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
