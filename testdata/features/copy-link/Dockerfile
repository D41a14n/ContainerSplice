FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e AS s
FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --link a.txt /opt/a.txt
COPY --link --chown=1000:1000 d /opt/d/
COPY --link --chown=1000:1000 a.txt /etc/app/a.txt
COPY --link --chmod=0640 a.txt /srv/x/a.txt
COPY --link --from=s --chown=1000 /etc/os-release /var/s/os-release
COPY --link --chown=1000 <<END /media/doc/x.txt
hello
END
ADD --link --chown=1000 n.tar /usr/z/
