FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --exclude=*.log --exclude=*_test.go.txt src /opt/a/
COPY --exclude=**/*.log --exclude=docs src /opt/b/
COPY --exclude=sub/deep --exclude=*.tmp src/ /opt/c/
COPY --exclude=src/app.go.txt src/app.go.txt src/notes.log /opt/d/
