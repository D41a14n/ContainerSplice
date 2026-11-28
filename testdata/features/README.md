Fixtures for the feature gate (docs/FEATURE-GATE.md). One directory per feature: Dockerfile, ctx/, optional gen.sh, FEATURE.md.
Bases are pinned in `BASES` (digest-pinned). Never use RUN or network in a fixture.

Directory entries and the gate (D-025): by default `ctrsp build` does not inspect a registry base (it never downloads base layers), so
it creates no WORKDIR / implicit-parent directory entries over such a base (accepted deviation KD-002). The gate harness therefore builds
the conformance images with `ctrsp build --inspect-base` (Docker-exact directory entries) and times ctrsp twice: default (decides the
verdict) and `--inspect-base`. Fixtures must NOT carry `KNOWN: ... KD-002` lines; a directory-entry diff under `--inspect-base` is a real finding. (Since D-048 the default mode inspects registry bases as well and no fixture carries `KNOWN-DEFAULT:` lines; the rest of this paragraph describes the mechanism as used up to gate run 6.) The only exception was the `KNOWN-DEFAULT:` section (reason tagged `KD-002-default`) of `copy-file` and `workdir-relative`: `run-gate.sh` also builds these two WITHOUT `--inspect-base` (`DEFAULT_CONF`) and compares in `conformance.py --mode default`, where only `KNOWN-DEFAULT:` lines apply; GATE.md shows the result in "default mode conformance".

