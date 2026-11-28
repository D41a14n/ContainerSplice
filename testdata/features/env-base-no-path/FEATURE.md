# env-base-no-path
Covers: a base image whose config has NO `PATH` (built by the harness: `crane append` of one tiny layer, platform set, tag `localhost:5000/mirror/nopath:1`, so it is not digest-pinned in BASES). BuildKit adds the default `PATH` to the config of such a base; ctrsp leaves the base config as it is. No layer.
Size class: small
Known differences from Docker: KD-009 (severity low): Docker's config has `PATH=/usr/local/sbin:...` plus `APP_ENV=prod`, ctrsp's only `APP_ENV=prod`. If the harness could not build the base the fixture reports an error (see logs/nopath.log).
Gate: PASS 2026-11-12 (D-050, source bb53bd5, m6i.2xlarge): conformance PASS in default and --inspect-base mode, pull-back equal, verdict FASTER. (First gated in run 6.)
KNOWN: config.Env -- KD-009 BuildKit adds the default PATH to a base config without PATH; ctrsp leaves the base config unchanged
