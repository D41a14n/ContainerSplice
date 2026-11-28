# copy-dockerignore
Covers: `.dockerignore` applied to `COPY . /opt/all/`: `**/*.log` (sub/y.log excluded), `*.tmp` (root-level root.tmp excluded), directory exclusion `cache` with a `!cache/keep.me` re-include inside it (negation path; cache/other.bin excluded, cache/keep.me copied). `.dockerignore` itself is an ordinary file and is copied by both unless a difference shows (that would be a finding).
Size class: small
Known differences from Docker: none known; docs/language.md says this was not verified against docker buildx. `Dockerfile.dockerignore` precedence is not covered (the harness keeps the Dockerfile outside the context). The directory entry `/opt/all/cache` may differ (ctrsp does not copy the excluded directory entry itself, per docs/language.md): if so that is a finding to be listed with a KD id.
Not yet run through the gate (Gate: pending).
