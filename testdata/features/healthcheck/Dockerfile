FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
HEALTHCHECK --interval=30s --timeout=5s --start-period=2s --retries=3 CMD curl -f http://localhost/ || exit 1
