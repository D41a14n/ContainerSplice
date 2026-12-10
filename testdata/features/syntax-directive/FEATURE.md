# syntax-directive
Covers: a `# syntax=` directive pinned by digest. ctrsp records it, warns and uses its own parser (it never fetches a frontend);
Docker downloads and runs the named frontend, so this is the one fixture where the Docker build needs Docker Hub. The image must be
the same.
Size class: small
Known differences from Docker: none expected.
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
