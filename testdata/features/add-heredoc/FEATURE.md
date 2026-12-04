# add-heredoc
Covers: `ADD <<EOF dest` (heredoc source, D-030): a plain file created in new parent directories, and a quoted delimiter (`<<"EOT"`, no expansion of `$HOME`) with `--chmod` and `--chown`. `ADD <<EOF` is declared to behave like `COPY <<EOF` (no unpacking).
Size class: small
Known differences from Docker: none declared. D-030 hand-checked COPY heredocs against Docker 29.9.2; ADD heredocs were not covered by the gate.
Gate: PASS 2026-12-03 (D-096; run 20261203T041209Z on cs-runner-2, m7i-flex.xlarge, source 3413252): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
Default mode (D-036, widened by D-048): the registry base is inspected by default (downloads the base layers it needs once per build), so the directories this instruction creates carry Docker's owner/mode without any flag; default-mode conformance must match (gated 2026-12-03 in default mode).
