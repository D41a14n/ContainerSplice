# from-scratch
Covers: `FROM scratch` + one COPY + exec-form CMD. No base image, so no pull for either tool.
Size class: small
Known differences from Docker: none known. KD-005 (architecture/os) and KD-006 (WorkingDir "/" and the default PATH) were fixed by D-025 (ctrsp writes linux/amd64, or the --platform value, WorkingDir "/" and PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin); predictions until the gate re-run.
Not yet run through the gate (added after the first AWS run, Gate: pending): the first result is a finding either way.
