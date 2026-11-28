# copy-symlinked-source-dir
Covers: a symlink to a DIRECTORY as the COPY source (`COPY dirlink /opt/dl/` and `COPY dirlink/ /opt/dl2/`). ctrsp resolves the symlink inside the context and copies the directory's contents (docs/language.md).
Size class: small
Known differences from Docker: none declared; whether BuildKit copies the link target's contents or the link itself is UNVERIFIED, this fixture decides it.
Gate: pending (first run is run 6; every prediction below is checked by it, a wrong prediction is a finding).
