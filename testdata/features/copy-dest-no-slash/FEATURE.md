# copy-dest-no-slash
Covers: `COPY hello.txt /opt` where `/opt` is a directory of the base image and the destination has no trailing slash. Docker copies the file INTO the directory (`/opt/hello.txt`); ctrsp does not inspect the base in its default mode and treats `/opt` as a file path, and with `--inspect-base` it finds the base directory and REFUSES the build (D-025: "a base directory at that path is now an error").
Size class: small
Known differences from Docker: KD-004. This fixture declares the refusal: the harness runs the conformance build with `--inspect-base`, requires Docker to build and ctrsp to fail, records REFUSED (not PASS) and takes no timing.
Gate: pending (first run is run 6; every prediction below is checked by it, a wrong prediction is a finding).
Expect: ctrsp-build-error
