# copy-link
Covers: `COPY --link`. BuildKit builds a `--link` layer on an empty base, so every implicit parent and destination directory is in the
layer (0755, the `--chown` owner) and replaces the base directory of the same name: after `COPY --link --chown=1000:1000 a.txt
/etc/app/a.txt` the image's /etc is owned by 1000:1000, and the second COPY makes /opt 1000:1000 although the first COPY created it.
With `--chmod` the result is that of a plain COPY (/srv/x 0640, /srv untouched). Measured on docker buildx 0.30.1 (probes l1-l11,
m1-m5, r1-r4, 2026-12-07); before this fixture ctrsp ignored `--link`, which this fixture caught (/opt owner).
The same holds for `COPY --link --from=<stage>` (/var), a heredoc (/media) and `ADD --link` of a tar archive (built by gen.sh): the directories
above the destination (/usr) are owned by `--chown`, an implicit directory inside the archive (u/) stays root:root (probes h1, s1,
a1-a5, 2026-12-08).
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
Changed after that run (2026-12-10): n.tar is built by gen.sh instead of being kept in git, and the heredoc goes to /media instead of another base directory. Compared with docker buildx 0.30.1 by hand: conformance PASS; not timed again.
