# Frozen copy of Go's gzip and flate

`gzip/gzip.go`, `gzip/gunzip.go` and `flate/` are `compress/gzip` and `compress/flate` from Go 1.27.5, unchanged except
for the import path of `flate` in the gzip files. ctrsp compresses image layers with them so that a newer Go toolchain
cannot change image digests. `gzip/frozen_test.go` pins the output. Licence: `LICENSE` (Go's BSD licence).

Change these files only on purpose, with a decision and a "Digest changes" entry in CHANGELOG.md.
