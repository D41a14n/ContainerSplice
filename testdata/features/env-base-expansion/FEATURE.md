# env-base-expansion
Covers: `ENV` values that expand a variable defined only in the BASE image's config (`$PATH`). Docker expands it from the base config, ctrsp does not see the base ENV and expands to empty (with a warning). No layer.
Size class: small
Known differences from Docker: KD-003 (D-019 register): base-image ENV is invisible to variable expansion, so `EXTRA_PATH` and `GREETING` differ in the config (Env).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
KNOWN: config.Env -- KD-003 base-image ENV is invisible to ctrsp's variable expansion
