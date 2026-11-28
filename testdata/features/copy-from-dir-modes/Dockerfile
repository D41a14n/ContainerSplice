FROM scratch AS tree
COPY tree /tree

FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --from=0 /tree /opt/tree
COPY --from=tree --chmod=0640 /tree/a.txt /opt/chmod/a.txt
