FROM scratch
RUN --mount=type=cache,target=/root/.cache pip install x
