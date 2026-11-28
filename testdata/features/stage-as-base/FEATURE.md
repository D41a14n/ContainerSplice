# stage-as-base
Covers: `FROM <stage>` as the base of the next stage: the whole config (ENV, LABEL, WORKDIR) and the layers are inherited; a relative `COPY` destination (`.`) resolves against the WORKDIR inherited from the base stage (`/srv`); `COPY --from=<base stage>` from the stage that is also the base.
Size class: small
Known differences from Docker: (1) `WORKDIR /srv` creates the `/srv` directory entry (root:root 0755) in its own layer since D-025, as Docker does; layer counts are not compared; (2) mtimes fixed to the epoch; (3) the history entries differ (not compared). KD-002 is fixed by D-025 (prediction: no fs diff), gate re-run pending.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; Gate: pending for the default mode).
