# onbuild-files-metadata

Covers: inherited ARG, ENV, WORKDIR, context COPY, stage COPY --from, local ADD,
LABEL, USER, EXPOSE, VOLUME, STOPSIGNAL, SHELL, HEALTHCHECK, ENTRYPOINT and CMD.
COPY uses the child build context; trigger ARG/ENV expand later triggers and child
labels. Consumed triggers must be absent from final metadata. No RUN is used.
Size class: small
Known differences from Docker: none expected with --inspect-base.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
