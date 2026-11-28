# copy-symlink-source
Covers: `COPY link.txt /opt/link.txt` where link.txt is a symlink to a file inside the context (ctrsp follows it and copies the content under the link's name).
Size class: small
Known differences from Docker: unknown; docs/language.md documents ctrsp's behaviour, whether BuildKit copies the target content or the link is what this fixture decides.
Not yet run through the gate (added after the first AWS run, Gate: pending): the first result is a finding either way.
