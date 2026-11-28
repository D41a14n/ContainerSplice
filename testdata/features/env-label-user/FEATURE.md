# env-label-user
Covers: `ARG` default, `ENV` (multi-pair, quoted, ARG expansion), `LABEL`, numeric `USER uid:gid`. No layer is produced.
Size class: small
Known differences from Docker: none expected. Base-image ENV (PATH) is not visible to ctrsp's variable expansion; not used here. Named users are not resolved by either tool at build time.
