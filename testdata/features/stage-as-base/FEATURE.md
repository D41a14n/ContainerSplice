# stage-as-base
Covers: `FROM <stage>` as the base of the next stage: the whole config (ENV, LABEL, WORKDIR) and the layers are inherited; a relative `COPY` destination (`.`) resolves against the WORKDIR inherited from the base stage (`/srv`); `COPY --from=<base stage>` from the stage that is also the base.
Size class: small
Known differences from Docker: (1) `WORKDIR /srv` creates the `/srv` directory entry (root:root 0755) in its own layer since D-025, as Docker does; layer counts are not compared; (2) mtimes fixed to the epoch; (3) the history entries differ (not compared). KD-002 is fixed by D-025 (prediction: no fs diff), gate re-run pending.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; (gated 2026-12-03 in default mode).
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
