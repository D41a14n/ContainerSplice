# copy-chown-names
Covers: `--chown` with names from the base image's /etc/passwd and /etc/group (alpine: nobody, nogroup, daemon): user only (primary group), user:group, name:number, number:name, `:group`, a directory source, `ADD`, `COPY --from` a stage, a heredoc source (D-134).
Size class: small
Known differences from Docker: none expected. Unknown names are refused by ctrsp (Docker silently uses 0); not in this fixture because the build fails by design.
Gate: PASS 2026-12-12 (run 20261212T124119Z, results bench/features/results/2026-12-12-chown-names): conformance PASS in default mode and with --inspect-base, verdict FASTER against docker-cold and docker-nocache.
