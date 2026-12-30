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

ENV SERVER_DIR=/aim-server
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
ENV VERSION=${VERSION} GIT_COMMIT=${GIT_COMMIT} GIT_BRANCH=${GIT_BRANCH} BUILD_DATE=${BUILD_TIME}
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    bash scripts/ci/build-binaries.sh "${SERVER_DIR}/_output/bin/platforms/${TARGETOS}/${TARGETARCH}" "${TARGETOS}" "${TARGETARCH}"
# aim-cmdutils is an operator CLI, not one of the services in start-config.yml.
# The runtime image copies only the services and tools listed in
# start-config.yml (one layer each, see below). Take the CLI from the
# linux-<arch> build artifact instead of shipping it inside every image.
RUN rm -f "${SERVER_DIR}/_output/bin/platforms/${TARGETOS}/${TARGETARCH}/aim-cmdutils"
RUN CGO_ENABLED=0 mage -compile "${SERVER_DIR}/_output/bin/aim-mage" \
      -goos "${TARGETOS}" -goarch "${TARGETARCH}" -ldflags "-s -w"

FROM alpine:3.21

# The builder already carries the CA bundle; copying it avoids running apk
# under QEMU for arm64 and keeps the runtime layer minimal.
COPY --from=builder /etc/ssl /etc/ssl

ENV SERVER_DIR=/aim-server
WORKDIR $SERVER_DIR

# Each service binary is copied as its own layer on purpose.
# A single ~840MB layer can only be uploaded as one blob on a single stream, so
# `docker push` to a high-latency registry crawls and cannot be retried per
# chunk. One layer per binary lets the registry client upload up to
# max-concurrent-uploads blobs in parallel and resume per layer after a failure.
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG OUTPUT_DIR=/aim-server/_output
ARG SERVICE_DIR=${OUTPUT_DIR}/bin/platforms/${TARGETOS}/${TARGETARCH}

COPY --from=builder ${OUTPUT_DIR}/bin/aim-mage ${OUTPUT_DIR}/bin/aim-mage
COPY --from=builder ${SERVICE_DIR}/aim-api ${SERVICE_DIR}/aim-api
COPY --from=builder ${SERVICE_DIR}/aim-crontask ${SERVICE_DIR}/aim-crontask
COPY --from=builder ${SERVICE_DIR}/aim-msggateway ${SERVICE_DIR}/aim-msggateway
COPY --from=builder ${SERVICE_DIR}/aim-msgtransfer ${SERVICE_DIR}/aim-msgtransfer
COPY --from=builder ${SERVICE_DIR}/aim-push ${SERVICE_DIR}/aim-push
COPY --from=builder ${SERVICE_DIR}/aim-rpc-auth ${SERVICE_DIR}/aim-rpc-auth
COPY --from=builder ${SERVICE_DIR}/aim-rpc-conversation ${SERVICE_DIR}/aim-rpc-conversation
COPY --from=builder ${SERVICE_DIR}/aim-rpc-friend ${SERVICE_DIR}/aim-rpc-friend
COPY --from=builder ${SERVICE_DIR}/aim-rpc-group ${SERVICE_DIR}/aim-rpc-group
COPY --from=builder ${SERVICE_DIR}/aim-rpc-qr ${SERVICE_DIR}/aim-rpc-qr
COPY --from=builder ${SERVICE_DIR}/aim-rpc-msg ${SERVICE_DIR}/aim-rpc-msg
COPY --from=builder ${SERVICE_DIR}/aim-rpc-third ${SERVICE_DIR}/aim-rpc-third
COPY --from=builder ${SERVICE_DIR}/aim-rpc-user ${SERVICE_DIR}/aim-rpc-user
COPY --from=builder ${OUTPUT_DIR}/bin/tools/${TARGETOS}/${TARGETARCH}/check-free-memory ${OUTPUT_DIR}/bin/tools/${TARGETOS}/${TARGETARCH}/check-free-memory
COPY --from=builder ${OUTPUT_DIR}/bin/tools/${TARGETOS}/${TARGETARCH}/check-component ${OUTPUT_DIR}/bin/tools/${TARGETOS}/${TARGETARCH}/check-component
COPY --from=builder /src/config $SERVER_DIR/config
COPY --from=builder /src/start-config.yml $SERVER_DIR/start-config.yml

# 镜像默认启动入口：校验配置后拉起全部服务；配置优先级为
# 程序默认值 < /aim-server/config/*.yml（仓库根 config/ 打包进镜像） < ENV 环境变量。
# 入口脚本不渲染或改写配置文件，Compose 不需要挂载 config。
COPY deploy/standalone/entrypoint.sh /opt/aim/entrypoint.sh
RUN chmod 0755 /opt/aim/entrypoint.sh

# 运行镜像只允许「Go 服务二进制 + config + entrypoint」。
# Python / Node / 虚拟环境等运维工具（例如 tools/sticker-ops 的批量入库脚本）
# 只能在本机或 CI 里跑，一旦混进镜像就在这里让构建失败，避免镜像膨胀。
RUN set -eu; \
    bad="$(find / -xdev \( -name 'python' -o -name 'python3' -o -name 'pip' -o -name 'pip3' \
        -o -name '*.py' -o -name '*.pyc' -o -name '*.whl' \
        -o -name 'node' -o -name 'node_modules' \) -print -quit)"; \
    if [ -n "$bad" ]; then \
        echo "forbidden runtime artifact in image: $bad" >&2; \
        echo "runtime image must contain only AIM Go binaries + config + entrypoint" >&2; \
        exit 1; \
    fi; \
    echo "runtime image payload:"; \
    du -sh /aim-server/_output/bin/platforms/*/* /aim-server/_output/bin/tools/*/* /aim-server/config 2>/dev/null || true

ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.title="aim-server" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${GIT_COMMIT}" \
      org.opencontainers.image.created="${BUILD_TIME}"

# 健康检查走 API 自己的 /healthz（存活探针）：只证明 HTTP 服务还能处理请求，
# 不查 PostgreSQL/Redis/对象存储，避免下游抖动把容器反复判死。
# 依赖就绪状态由 /readyz 暴露给外部监控，不参与容器的自动重启判定。
# start-period 覆盖容器内 13 个服务进程与 API 首次 Schema 同步的时间。
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s --retries=3 \
  CMD wget -q -O /dev/null --timeout=3 http://127.0.0.1:10002/healthz || exit 1

# API 与 WebSocket Gateway
EXPOSE 10002 10001

# 默认入口会先校验配置；传参数时脚本会直接 exec 该命令，便于排查。
ENTRYPOINT ["/opt/aim/entrypoint.sh"]
