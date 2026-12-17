FROM scratch AS users
COPY passwd group /etc/
COPY --chown=app f.txt /srv/app/f.txt

FROM users AS child
COPY --chown=app:web f.txt /child.txt

FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY passwd group /etc/
COPY --chown=app f.txt /opt/app.txt
COPY --chown=app:web f.txt /opt/app-web.txt
COPY --chown=1234 f.txt /opt/numeric-like-name.txt
COPY --from=child --chown=app:web /child.txt /opt/from-child.txt
COPY --from=users --chown=app /srv/app/ /opt/home/
