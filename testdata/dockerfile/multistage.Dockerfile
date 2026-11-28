FROM registry.example/tools@sha256:0000000000000000000000000000000000000000000000000000000000000000 AS tools
WORKDIR /out
COPY tool.sh .

FROM scratch AS rootfs
COPY --from=tools /out/tool.sh /bin/tool.sh
COPY --from=0 --parents /out/a/b.txt /

FROM rootfs
ENV PATH=/bin
CMD ["/bin/tool.sh"]
