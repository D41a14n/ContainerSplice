# onbuild-env

Covers: authored ONBUILD ENV/LABEL stored on an earlier stage, consumed before
child variable expansion, child override, and removal from final trigger metadata.
Size class: small
Known differences from Docker: none expected for this fixture.
Gate: PASS 2026-11-12 (D-050, source bb53bd5, m6i.2xlarge): conformance PASS in default and --inspect-base mode, pull-back equal, verdict FASTER.
