# copy-exclude-negated
Covers: `COPY --exclude=*.log --exclude=!keep.log` (a negated pattern). ctrsp refuses negated exclude patterns (D-031: "not wired", because BuildKit's semantics were not verified).
Size class: small
Known differences from Docker: this fixture declares the refusal (`Expect: ctrsp-build-error`): the harness requires Docker to build (if BuildKit rejects the pattern too, the Docker build fails and the row reports an error, which is itself the finding), requires ctrsp to fail, records REFUSED and takes no timing.
Gate: PASS 2026-12-03 (D-096; refusal fixture: ctrsp refuses it as declared, run 20261203T041209Z on cs-runner-2, source 3413252).
Expect: ctrsp-build-error
