# syntax=docker/dockerfile:1

# --- Stage 1: Build the Go binary ---
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ENV GOTOOLCHAIN=local

ARG TARGETOS
ARG TARGETARCH
# Only explicitly stamped builds may use version arguments from the caller.
ARG BUILD_METADATA=source
ARG VERSION
ARG COMMIT
ARG DATE

# Install git and CA certs (if needed for Go modules)
RUN apk add --no-cache git ca-certificates

WORKDIR /app

COPY --link go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY --link Dockerfile main.go ./
COPY --link internal ./internal

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu -o pipefail; \
    case "$BUILD_METADATA" in \
      source) \
        fingerprint="$( \
          { printf '%s\n' Dockerfile go.mod go.sum main.go; find internal -type f -name '*.go' ! -name '*_test.go'; } \
          | LC_ALL=C sort \
          | while IFS= read -r file; do \
              printf '%s\n' "$file"; \
              sed 's/\r$//' "$file" | sha256sum | cut -c1-64; \
            done \
          | sha256sum | cut -c1-16)"; \
        VERSION="local+sha.$fingerprint"; \
        COMMIT=unknown; \
        DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; \
        ;; \
      provided) \
        : "${VERSION:?missing VERSION}" "${COMMIT:?missing COMMIT}" "${DATE:?missing DATE}"; \
        ;; \
      *) echo "Invalid BUILD_METADATA" >&2; exit 1 ;; \
    esac; \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags="-s -w -X github.com/RCooLeR/jinko-exporter/bridge/internal/buildinfo.Version=${VERSION} -X github.com/RCooLeR/jinko-exporter/bridge/internal/buildinfo.Commit=${COMMIT} -X github.com/RCooLeR/jinko-exporter/bridge/internal/buildinfo.Date=${DATE}" \
    -o /out/jinko-exporter .

# --- Stage 2: Create a lightweight image with the binary only ---
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Add CA certificates for upstream HTTPS and a fixed non-root identity.
RUN apk add --no-cache ca-certificates \
    && addgroup -S -g 65532 appuser \
    && adduser -S -D -H -u 65532 -G appuser appuser

COPY --from=builder --chown=65532:65532 --chmod=0555 /out/jinko-exporter /jinko-exporter

EXPOSE 9876

USER 65532:65532
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --start-interval=2s --retries=3 CMD ["/jinko-exporter", "healthcheck"]
ENTRYPOINT ["/jinko-exporter"]
CMD ["serve"]
