# syntax=docker/dockerfile:1

# --- frontend ---
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /w
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# --- binary ---
# The toolchain is pinned to match go.mod. tailscale.com pulls in gVisor
# netstack, so expect a slow cold build and a ~30 MB binary; that is the cost of
# joining the tailnet in-process instead of running tailscaled.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
ARG PAPAYA_VERSION=0.1.0
RUN apk add --no-cache git
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
COPY --from=web /w/dist ./web/dist

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X github.com/martoast/papaya/internal/version.Version=${PAPAYA_VERSION}" \
    -o /papaya ./cmd/papaya

# --- runner binaries (optional; 0 bytes added when INCLUDE_RUNNER=0) ---
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS runners
ARG PAPAYA_VERSION=0.1.0
ARG INCLUDE_RUNNER=0
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    mkdir -p /runners; \
    if [ "${INCLUDE_RUNNER}" = "1" ]; then \
      LDFLAGS="-s -w -X github.com/martoast/papaya/internal/version.Version=${PAPAYA_VERSION}"; \
      CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -ldflags="${LDFLAGS}" -o /runners/papaya-runner-linux-amd64  ./cmd/papaya-runner; \
      CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -ldflags="${LDFLAGS}" -o /runners/papaya-runner-linux-arm64  ./cmd/papaya-runner; \
      CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="${LDFLAGS}" -o /runners/papaya-runner-darwin-arm64 ./cmd/papaya-runner; \
      for bin in \
        /runners/papaya-runner-linux-amd64 \
        /runners/papaya-runner-linux-arm64 \
        /runners/papaya-runner-darwin-arm64; do \
        test -f "$bin"; \
        test -x "$bin"; \
        size=$(wc -c < "$bin"); \
        test "$size" -gt 1000000; \
      done; \
      ls -la /runners; \
    fi

# --- runtime ---
# alpine rather than scratch: CA certificates are needed to reach the Tailscale
# control plane, and the process must not run as root.
FROM alpine:3.20
RUN apk add --no-cache ca-certificates \
 && adduser -D -u 10001 papaya \
 && mkdir -p /var/lib/papaya /etc/papaya /usr/local/share/papaya/runners \
 && chown -R papaya /var/lib/papaya

COPY --from=build /papaya /usr/local/bin/papaya
COPY --from=runners /runners/ /usr/local/share/papaya/runners/

USER papaya

# No EXPOSE and no HEALTHCHECK on purpose. The listener lives on the tsnet
# netstack, not on a host interface, so there is no container-local port to
# publish or probe. Check liveness from the tailnet: curl http://<hostname>/healthz
ENTRYPOINT ["/usr/local/bin/papaya"]
