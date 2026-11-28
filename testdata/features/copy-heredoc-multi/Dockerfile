FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
ARG VERSION=1.2
WORKDIR /srv
COPY --chmod=0755 --chown=1000:1000 <<RUN <<'RAW' /opt/multi/bin/
#!/bin/sh
echo version=$VERSION
RUN
version=$VERSION
RAW
COPY --chown=1000:1000 <<EOF conf/app.conf
name=app
EOF
COPY <<NOTES ./
notes
NOTES
