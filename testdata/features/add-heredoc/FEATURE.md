# add-heredoc
Covers: `ADD <<EOF dest` (heredoc source, D-030): a plain file created in new parent directories, and a quoted delimiter (`<<"EOT"`, no expansion of `$HOME`) with `--chmod` and `--chown`. `ADD <<EOF` is declared to behave like `COPY <<EOF` (no unpacking).
Size class: small
Known differences from Docker: none declared. D-030 hand-checked COPY heredocs against Docker 29.9.2; ADD heredocs were not covered by the gate.
Gate: pending (first run is run 6; every prediction below is checked by it, a wrong prediction is a finding).
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (**Gate: pending (default-mode re-run needed)**).
