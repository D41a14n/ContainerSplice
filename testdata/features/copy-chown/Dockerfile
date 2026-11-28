FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --chown=1000:1000 a.txt /opt/a.txt
COPY --chown=2000 b.txt /opt/b.txt
COPY --chown=1000:3000 files/ /opt/files/
