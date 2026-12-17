FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e AS src
COPY a.txt /src/a.txt

FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --chown=nobody a.txt /opt/user-only.txt
COPY --chown=nobody:nogroup b.txt /opt/user-group.txt
COPY --chown=nobody:1000 a.txt /opt/name-num.txt
COPY --chown=1000:nogroup a.txt /opt/num-name.txt
COPY --chown=:nogroup a.txt /opt/group-only.txt
COPY --chown=daemon:daemon files/ /srv/files/
ADD --chown=nobody:nogroup b.txt /opt/add.txt
COPY --from=src --chown=nobody:nogroup /src/a.txt /opt/from-stage.txt
COPY --chown=nobody <<EOF /opt/heredoc.txt
hi
EOF
