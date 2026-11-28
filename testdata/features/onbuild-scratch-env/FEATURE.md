# onbuild-scratch-env

Covers: a parent built FROM scratch has a platform-default PATH; its inherited
ONBUILD ENV must see that PATH before expanding the child's LABEL.
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-11-12 (D-050, source bb53bd5, m6i.2xlarge): conformance PASS in default and --inspect-base mode, pull-back equal, verdict FASTER. Conformance from the untimed re-check after the comparator fix for images without layers.
