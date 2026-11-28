# onbuild-files-metadata

Covers: inherited ARG, ENV, WORKDIR, context COPY, stage COPY --from, local ADD,
LABEL, USER, EXPOSE, VOLUME, STOPSIGNAL, SHELL, HEALTHCHECK, ENTRYPOINT and CMD.
COPY uses the child build context; trigger ARG/ENV expand later triggers and child
labels. Consumed triggers must be absent from final metadata. No RUN is used.
Size class: small
Known differences from Docker: none expected with --inspect-base.
Gate: PASS 2026-11-12 (D-050, source bb53bd5, m6i.2xlarge): conformance PASS in default and --inspect-base mode, pull-back equal, verdict FASTER.
