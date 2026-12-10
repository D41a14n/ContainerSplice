# maintainer
Covers: `MAINTAINER name` (deprecated in Docker; ctrsp warns). Docker sets only the config's top-level `author` field (no label); the
comparator checks it as `config.author`. The COPY only gives the image a layer.
Size class: small
Known differences from Docker: none expected. Docker also writes a history entry with no layer; history is not compared.
Gate: PASS 2026-12-08 (run 20261208T055236Z, source d9746eb0, bench/features/results/2026-12-08-2): conformance PASS in default mode, verdict FASTER; the first build with an empty base-layer index is also FASTER than docker-cold and gives the same digest as a later build.
