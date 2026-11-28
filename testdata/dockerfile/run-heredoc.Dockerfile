FROM scratch
RUN <<EOF
set -e
echo hi > /x
EOF
