FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
ADD <<EOF /opt/added/note.txt
line one
line two
EOF
ADD --chmod=0755 --chown=1000:1000 <<"EOT" /opt/bin/run.sh
#!/bin/sh
echo $HOME
EOT
