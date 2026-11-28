# ContainerSplice

ContainerSplice assembles container images from files and image metadata using
the non-executing subset of the Dockerfile language. It uses go-containerregistry
and never executes `RUN` instructions.

Supported instructions and known differences from Docker are listed in
[the language reference](docs/language.md) and [the ONBUILD policy](docs/ONBUILD.md).
Features marked Experimental have not passed [the gate](docs/FEATURE-GATE.md) yet.

The command is `ctrsp` and the Go module is `containersplice.org/containersplice`.

Build the existing command from source:

```bash
go build -o ctrsp ./cmd/ctrsp
./ctrsp version
./ctrsp check -f Dockerfile
./ctrsp build --layout ./image .
./ctrsp build -t registry.example.com/app:1 --push .
./ctrsp build -h
```

Use a Dockerfile containing the supported file and metadata instructions and a
local build context.

## Website

The source of containersplice.org is in `site/`. `python3 site/build.py` builds it and
`python3 site/check.py` checks it.
