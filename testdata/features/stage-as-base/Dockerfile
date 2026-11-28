FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e AS base
ENV APP_ENV=prod
LABEL stage=base
WORKDIR /srv
COPY conf/app.conf conf/

FROM base
ENV EXTRA=1
COPY version.txt .
COPY --from=base /srv/conf/app.conf /opt/app.conf.copy
