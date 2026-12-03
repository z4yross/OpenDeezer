# syntax=docker/dockerfile:1
#
# odrelay, the Connect relay: a static Go binary on distroless, ~7 MB.
#
# Needs BuildKit (Docker 23+ uses it by default; otherwise DOCKER_BUILDKIT=1):
# the build stage uses cache mounts, and building the "prebuilt" target must
# skip the build stage.
#
# Build from the repository root (the context needs go.mod):
#   docker buildx build --platform linux/arm64 -f packaging/odrelay/Dockerfile -t odrelay:latest .
# The build stage runs on the build machine's own platform and cross-compiles,
# so no emulation is needed for arm64.
#
# On a host without the sources (the Pi), the "prebuilt" target packs a binary
# cross-compiled elsewhere (see deploy.sh):
#   docker build --target prebuilt -t odrelay:latest .   # context holds ./odrelay

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=arm64
WORKDIR /src
COPY go.mod go.sum ./
COPY internal/relay ./internal/relay
COPY cmd/odrelay ./cmd/odrelay
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w" -o /out/odrelay ./cmd/odrelay

FROM gcr.io/distroless/static-debian12:nonroot AS prebuilt
COPY --chmod=0755 odrelay /odrelay
USER nonroot:nonroot
ENTRYPOINT ["/odrelay"]

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
COPY --from=build /out/odrelay /odrelay
USER nonroot:nonroot
ENTRYPOINT ["/odrelay"]
