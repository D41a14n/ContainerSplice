FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
ARG GREETING=hello
COPY <<EOF /opt/heredoc/unquoted.txt
greeting=$GREETING
back=\$GREETING
EOF
COPY <<'EOF' /opt/heredoc/quoted.txt
greeting=$GREETING
EOF
COPY <<-EOF /opt/heredoc/dash.txt
	indented
		twice
plain
	EOF
COPY <<EOF /opt/heredoc/empty.txt
EOF
