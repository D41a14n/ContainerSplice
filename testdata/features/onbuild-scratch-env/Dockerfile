FROM scratch AS parent
ONBUILD ENV OBSERVED=$PATH
FROM parent
LABEL org.example.observed=$OBSERVED
