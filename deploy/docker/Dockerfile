# Builds any one of the binaries: docker build --build-arg BIN=shop -f deploy/docker/Dockerfile .
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY . .
ARG BIN
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -n "$BIN" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app "./cmd/$BIN"

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
