# copy-chown-names-own-passwd
Covers: `--chown` names from an /etc/passwd and /etc/group written by an earlier COPY of the same build (over scratch and over alpine, where they replace the base files), a stage built FROM an earlier stage, `COPY --from` (names from the destination stage), and a number that is also a user name (`1234` stays uid 1234, gid 1234) (D-134).
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-12-12: speed in run 20261212T124119Z (bench/features/results/2026-12-12-chown-names, fixture then used /home/app), verdict FASTER; conformance re-run on the current fixture (/srv/app) PASS in default mode and with --inspect-base (bench/features/results/2026-12-12-chown-names-recheck).
