# syntax=docker/dockerfile:1

# Build on the build machine's own platform and cross-compile, so multi-arch
# images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/cyclops ./cmd/cyclops

# distroless/static runs as root by default, which can read the Docker
# socket. See the README for running as a non-root user.
FROM gcr.io/distroless/static
COPY --from=build /out/cyclops /cyclops
ENV CYCLOPS_DATA_DIR=/data
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/cyclops", "healthcheck"]
ENTRYPOINT ["/cyclops"]
