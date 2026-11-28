FROM scratch AS artifacts
COPY payload.txt /built.txt
FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e AS parent
ONBUILD ARG MESSAGE=hello
ONBUILD ENV TRIGGER_PORT=8080 MESSAGE_SEEN=$MESSAGE
ONBUILD WORKDIR /opt/onbuild
ONBUILD COPY --chmod=0600 payload.txt copied.txt
ONBUILD COPY --from=artifacts /built.txt artifact.txt
ONBUILD ADD payload.txt added.txt
ONBUILD LABEL org.example.onbuild=applied
ONBUILD USER 1000:1000
ONBUILD EXPOSE $TRIGGER_PORT/tcp
ONBUILD VOLUME /var/lib/onbuild
ONBUILD STOPSIGNAL SIGTERM
ONBUILD SHELL ["/bin/sh", "-ec"]
ONBUILD HEALTHCHECK --interval=30s CMD ["/bin/true"]
ONBUILD ENTRYPOINT ["/bin/cat"]
ONBUILD CMD ["copied.txt"]
FROM parent
LABEL org.example.child=$MESSAGE_SEEN
