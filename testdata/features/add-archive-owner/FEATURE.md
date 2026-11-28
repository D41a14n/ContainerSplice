# add-archive-owner
Covers: `ADD` of a local tar with archive-owned entries (uid/gid 1234), a setuid file (4755), a setgid file (2755) and a sticky directory (1777): once with `--chown=2000:2000` (owner replaced on every extracted entry and on the created destination directory) and once without (archive owners kept).
Size class: small
Known differences from Docker: KD-017 (security-first, intentional): setuid, setgid and sticky bits of archive entries are cleared; KD-016 is closed for the default mode by D-036 and D-048 (the destination directory gets its entry); it remains only under `--no-inspect-base`.
Gate: pending (first run is run 6; every prediction below is checked by it, a wrong prediction is a finding).
KNOWN: fs.diff:/srv/arc/suid:mode -- KD-017 setuid bit cleared by ctrsp (archive source is untrusted)
KNOWN: fs.diff:/srv/arc/sgid:mode -- KD-017 setgid bit cleared by ctrsp
KNOWN: fs.diff:/srv/arc/sticky:mode -- KD-017 sticky bit cleared by ctrsp (1777 becomes 0777)
KNOWN: fs.diff:/srv/keep/suid:mode -- KD-017 setuid bit cleared by ctrsp (archive source is untrusted)
KNOWN: fs.diff:/srv/keep/sgid:mode -- KD-017 setgid bit cleared by ctrsp
KNOWN: fs.diff:/srv/keep/sticky:mode -- KD-017 sticky bit cleared by ctrsp (1777 becomes 0777)
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (**Gate: pending (default-mode re-run needed)**).
