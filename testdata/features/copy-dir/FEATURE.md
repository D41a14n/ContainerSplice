# copy-dir
Covers: `COPY app/ /opt/app/` on a nested tree, with two relative symlinks (stored as symlinks, never followed) and an empty directory.
Size class: small
Known differences from Docker: none known. KD-002 (destination directory entry `/opt/app`) was fixed by D-025 (prediction: no diff), gate re-run pending. A directory source copies its contents.
Conformance is checked with `ctrsp build --inspect-base` (D-025); since D-048 the default mode inspects the registry base too and must give the same result (only `--no-inspect-base` omits these directory entries; Gate: pending for the default mode).
