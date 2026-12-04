# copy-symlink-source
Covers: `COPY link.txt /opt/link.txt` where link.txt is a symlink to a file inside the context (ctrsp follows it and copies the content under the link's name).
Size class: small
Known differences from Docker: unknown; docs/language.md documents ctrsp's behaviour, whether BuildKit copies the target content or the link is what this fixture decides.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
