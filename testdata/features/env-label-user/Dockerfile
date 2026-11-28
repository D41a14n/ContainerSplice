FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
ARG VERSION=1.2.3
ENV APP_ENV=production APP_VERSION=$VERSION
ENV GREETING="hello world"
LABEL org.example.title="demo" org.example.version=$VERSION
LABEL description="two words"
USER 1000:1000
