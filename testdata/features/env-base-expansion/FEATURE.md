# env-base-expansion
Covers: `ENV` values that expand a variable defined only in the BASE image's config (`$PATH`). Docker expands it from the base config, ctrsp does not see the base ENV and expands to empty (with a warning). No layer.
Size class: small
Known differences from Docker: KD-003 (D-019 register): base-image ENV is invisible to variable expansion, so `EXTRA_PATH` and `GREETING` differ in the config (Env).
Gate: PASS 2026-11-12 (D-050, source bb53bd5, m6i.2xlarge): conformance PASS in default and --inspect-base mode, pull-back equal, verdict FASTER. (First gated in run 6.)
KNOWN: config.Env -- KD-003 base-image ENV is invisible to ctrsp's variable expansion
