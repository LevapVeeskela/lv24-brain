# syntax=docker/dockerfile:1
# LV24 Brain server image. Build from the repository root:
#   docker build -f deploy/Dockerfile -t lv24-brain-server:local .
# Release images (linux/amd64, linux/arm64) are published to
# ghcr.io/levapveeskela/lv24-brain-server by .github/workflows/release.yml.
# The build stages run on the build host; Go cross-compiles for TARGETARCH.
#
# The web console (web/console) is built by Node and embedded into the
# binary. An API-only image skips that stage and embeds the placeholder page:
#   docker build -f deploy/Dockerfile --build-arg CONSOLE=off -t lv24-brain-server:api .
# CONSOLE is on or off. Only BuildKit skips the unused stage: the legacy
# builder (DOCKER_BUILDKIT=0) builds the Node stage even with CONSOLE=off.
ARG CONSOLE=on

FROM --platform=$BUILDPLATFORM node:22-alpine@sha256:1314fb30ec37592d5845e5a160d522c0e680972aa534549940b8d73bde88481a AS console-on
# The same layout as the repository, so the console's relative paths work.
WORKDIR /src/web/console
COPY web/console/package.json web/console/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY web/console ./
COPY internal/adapters/httpapi/openapi.json /src/internal/adapters/httpapi/openapi.json
ENV BRAIN_CONSOLE_OUT_DIR=/out/console
RUN npm run build && test -f /out/console/index.html

FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18 AS console-off
RUN mkdir -p /out/console

# CONSOLE must be "on" or "off". Any other value fails on this line with
# "pull access denied" for an image named console-<value>.
FROM console-${CONSOLE} AS console

FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18 AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY --from=console /out/console/ ./internal/adapters/webconsole/dist/

ARG VERSION=dev
ARG COMMIT=dev
ARG DATE=unknown
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -ldflags "-s -w \
      -X github.com/levapveeskela/lv24-brain/internal/version.Version=${VERSION} \
      -X github.com/levapveeskela/lv24-brain/internal/version.Commit=${COMMIT} \
      -X github.com/levapveeskela/lv24-brain/internal/version.Date=${DATE}" \
    -o /out/brain-server ./cmd/brain-server

FROM alpine:3.22@sha256:bfe7ceb9f09ec0566c48fb93356e45a47a00be5a1dd14fa5b909e7709c66b034

LABEL org.opencontainers.image.source="https://github.com/LevapVeeskela/lv24-brain" \
      org.opencontainers.image.description="LV24 Brain server: team mode for the lv24-brain project memory" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.documentation="https://brain.lv24.by" \
      org.opencontainers.image.url="https://brain.lv24.by"

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 brain \
    && adduser -S -D -H -u 10001 -G brain brain \
    && install -d -m 0700 -o 10001 -g 10001 /var/lib/lv24-brain

COPY --from=build /out/brain-server /usr/local/bin/brain-server

USER 10001:10001
EXPOSE 8080
ENV BRAIN_ADDR=0.0.0.0:8080
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/brain-server"]
