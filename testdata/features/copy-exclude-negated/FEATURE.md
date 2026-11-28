# copy-exclude-negated
Covers: `COPY --exclude=*.log --exclude=!keep.log` (a negated pattern). ctrsp refuses negated exclude patterns (D-031: "not wired", because BuildKit's semantics were not verified).
Size class: small
Known differences from Docker: this fixture declares the refusal (`Expect: ctrsp-build-error`): the harness requires Docker to build (if BuildKit rejects the pattern too, the Docker build fails and the row reports an error, which is itself the finding), requires ctrsp to fail, records REFUSED and takes no timing.
Gate: pending (first run is run 6; every prediction below is checked by it, a wrong prediction is a finding).
Expect: ctrsp-build-error
