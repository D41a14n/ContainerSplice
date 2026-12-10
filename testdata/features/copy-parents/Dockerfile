FROM alpine:3.20@sha256:c64c687cbea9300178b30c95835354e34c4e4febc4badfe27102879de0483b5e
COPY --parents a/b/c/f1.txt /p1/
COPY --parents ./a/./b/c/f1.txt /p2/
COPY --parents --chown=1000:1000 --chmod=0640 a/b/c/f1.txt /p3/
COPY --parents --chown=1000 a/b/c/*.txt x/y/h.txt /p4/
COPY --parents a/b /p5/
COPY --parents a/b/c/f2.txt /p6/f2.txt
COPY --parents a/./b/./c/f1.txt a/b/c/f2.txt /p7/
COPY --parents p/./s/f q/./s/g /p8/
