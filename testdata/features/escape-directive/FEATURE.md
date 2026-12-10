# escape-directive
Covers: the escape parser directive (`# escape=` followed by a backtick): a backtick continues a line and escapes a quote, a backslash is a plain character
(ENV WINPATH=C:\tools\bin).
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
