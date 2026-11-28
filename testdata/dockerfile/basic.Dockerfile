# syntax=docker/dockerfile:1
ARG BASE=registry.example/golden/base
ARG DIGEST=sha256:0000000000000000000000000000000000000000000000000000000000000000
FROM --platform=linux/amd64 ${BASE}@${DIGEST} AS app
ARG VERSION=1.2.3
ENV APP_HOME=/opt/app APP_VERSION=$VERSION
LABEL org.opencontainers.image.version="$VERSION" maintainer=me
WORKDIR $APP_HOME
USER 1000:1000
COPY --chown=1000:1000 --chmod=0644 --link app.conf conf/ $APP_HOME/
EXPOSE 8080 53/udp
VOLUME ["/data", "/cache"]
STOPSIGNAL SIGTERM
SHELL ["/bin/bash", "-c"]
HEALTHCHECK --interval=30s --timeout=3s --retries=2 CMD curl -f http://localhost:8080/ || exit 1
ENTRYPOINT ["/opt/app/bin/server"]
CMD ["--port", "8080"]
ONBUILD COPY . /src
MAINTAINER Jane <jane@example.com>
