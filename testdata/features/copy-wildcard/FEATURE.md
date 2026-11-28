# copy-wildcard
Covers: `COPY a*.txt /opt/w/` (wildcard expanded in the context, several matches into a directory). `**` is rejected by ctrsp and not covered.
Size class: small
Known differences from Docker: none known; docs/language.md says the wildcard result was never compared with docker buildx, so this fixture is the first comparison.
Not yet run through the gate (added after the first AWS run, Gate: pending): the first result is a finding either way.
