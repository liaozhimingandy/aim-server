# AIM Server image.
# Build stage uses the repository's real cmd entrypoints; runtime only carries
# the compiled binaries and a precompiled mage launcher. No Go toolchain or
# module cache is shipped in the final image.
ARG TARGETOS=linux
ARG TARGETARCH=amd64

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS
ARG TARGETARCH
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
RUN apk add --no-cache bash git ca-certificates

ENV SERVER_DIR=/openim-server
WORKDIR /src

# Download dependencies before copying the full source so source edits do not
# invalidate the expensive module layer. The module/build caches are BuildKit
# cache mounts, so they are not shipped in the final image.
COPY go.mod go.sum ./
# The main module has local replace directives, so their go.mod files must be
# present before dependency resolution. Copy only these small module trees;
# the rest of the source is copied after the download layer.
COPY third_party/aim-gomake ./third_party/aim-gomake
COPY third_party/aim-protocol ./third_party/aim-protocol
COPY third_party/aim-tools ./third_party/aim-tools
RUN --mount=type=cache,target=/go/pkg/mod go mod download
RUN --mount=type=cache,target=/go/pkg/mod go install github.com/magefile/mage@v1.15.0
COPY . .

ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG GIT_BRANCH=unknown
ARG BUILD_TIME=unknown
ARG INCLUDE_CMDUTILS=false
ENV VERSION=${VERSION} GIT_COMMIT=${GIT_COMMIT} GIT_BRANCH=${GIT_BRANCH} BUILD_DATE=${BUILD_TIME}
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    bash scripts/ci/build-binaries.sh "${SERVER_DIR}/_output/bin/platforms/${TARGETOS}/${TARGETARCH}" "${TARGETOS}" "${TARGETARCH}"
# aim-cmdutils is an operator CLI, not one of the services in start-config.yml.
# Keep it out of the runtime image by default; build with
# --build-arg INCLUDE_CMDUTILS=true when the container must ship the CLI.
RUN if [ "${INCLUDE_CMDUTILS}" != "true" ]; then \
      rm -f "${SERVER_DIR}/_output/bin/platforms/${TARGETOS}/${TARGETARCH}/aim-cmdutils"; \
    fi
RUN CGO_ENABLED=0 mage -compile "${SERVER_DIR}/_output/bin/aim-mage" \
      -goos "${TARGETOS}" -goarch "${TARGETARCH}" -ldflags "-s -w"

FROM alpine:3.21

# The builder already carries the CA bundle; copying it avoids running apk
# under QEMU for arm64 and keeps the runtime layer minimal.
COPY --from=builder /etc/ssl /etc/ssl

ENV SERVER_DIR=/openim-server
WORKDIR $SERVER_DIR

COPY --from=builder $SERVER_DIR/_output $SERVER_DIR/_output
COPY --from=builder /src/config $SERVER_DIR/config
COPY --from=builder /src/start-config.yml $SERVER_DIR/start-config.yml

ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.title="aim-server" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${GIT_COMMIT}" \
      org.opencontainers.image.created="${BUILD_TIME}"

HEALTHCHECK --interval=30s --timeout=5s --start-period=120s --retries=3 \
  CMD nc -z 127.0.0.1 10002 || exit 1

ENTRYPOINT ["sh", "-c", "/openim-server/_output/bin/aim-mage start && exec tail -f /dev/null"]
