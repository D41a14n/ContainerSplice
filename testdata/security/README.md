# testdata/security

Crafted inputs for the hardening pass (docs/SECURITY-HARDENING.md). Everything here is **hostile on purpose**; nothing is ever executed.

- `dockerfile/*.Dockerfile`: every file must be rejected by the parser with a located `run-not-supported` error
  (`TestSecurityCraftedDockerfilesAreRejected`, `internal/dockerfile`).

Other adversarial inputs (symlink farms, tar bombs, hostile names) are built in the tests themselves, in temporary directories, because their
point is a file system layout that git cannot carry (symlinks to outside paths, FIFOs, names with newlines). Fuzz corpora live next to the
code under test: `internal/dockerfile/testdata/fuzz/`, `internal/image/testdata/fuzz/`, `cmd/ctrsp/testdata/fuzz/`.
