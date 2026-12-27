# Frozen copy of Go's gzip and flate

`gzip/gzip.go`, `gzip/gunzip.go` and `flate/` are `compress/gzip` and `compress/flate` from Go 1.27.5, unchanged except
for the import path of `flate` in the gzip files. ctrsp compresses image layers with them so that a newer Go toolchain
cannot change image digests. `gzip/frozen_test.go` pins the output. Licence: `LICENSE` (Go's BSD licence).

Change these files only on purpose, with a decision and a "Digest changes" entry in CHANGELOG.md.

To check the copy against Go's source (with the go1.27.5 toolchain installed, for example `GOTOOLCHAIN=go1.27.5`):

```sh
G=$(GOTOOLCHAIN=go1.27.5 go env GOROOT)/src/compress
diff -r -x '*_test.go' -x testdata "$G/flate" internal/third_party/flate     # no output
diff "$G/gzip/gzip.go" internal/third_party/gzip/gzip.go                     # only the flate import
diff "$G/gzip/gunzip.go" internal/third_party/gzip/gunzip.go                 # only the flate import
```

Go's security fixes no longer reach this copy. The daily dependency watch (`tools/deps-watch/report.sh`) lists every fix
Go makes in `compress/flate` or `compress/gzip` after Go 1.27.5.
