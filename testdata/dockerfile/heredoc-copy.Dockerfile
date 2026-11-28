FROM scratch
ARG NAME=world
COPY <<EOF /etc/greeting
hello $NAME
EOF
COPY <<'EOF' /etc/raw
hello $NAME
EOF
