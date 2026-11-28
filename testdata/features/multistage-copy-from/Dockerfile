FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e AS build
COPY app/ /build/app/
COPY --chmod=0755 bin/tool.sh /build/bin/tool

FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --from=build /build/app/ /opt/app/
COPY --from=build /build/bin/tool /usr/local/bin/tool
COPY --from=build --chown=1000:1000 /etc/alpine-release /opt/release
COPY --from=0 /etc/os-release /opt/os-release
