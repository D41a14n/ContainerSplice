# copy-chown
Covers: numeric `--chown=uid:gid`, `--chown=uid` (Docker sets gid = uid), `--chown` on a directory source (applies to the destination directory and its content).
Size class: small
Known differences from Docker: none expected. Names (`--chown=app:app`) need an /etc/passwd lookup and are not supported by ctrsp; not covered.
Implicit parent directories (`/opt`) are root:root in both.
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (**Gate: pending (default-mode re-run needed)**).
