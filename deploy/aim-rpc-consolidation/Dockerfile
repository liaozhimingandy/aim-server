# AIM RPC 整合容器镜像
# 基镜像使用本地已存在的 alpine:latest（离线环境，无法拉取 ghcr/官方镜像）
FROM alpine:latest

WORKDIR /aim

# 七个 RPC 的静态二进制（linux/amd64，CGO_ENABLED=0）
COPY bin/ /aim/bin/
# 与宿主机一致的配置目录（仅数据源地址按容器网络做了归一化，端口/服务名/服务发现拓扑不变）
COPY config/ /aim/config/
# Kafka 回环中继（bin/relay 已随 bin/ 一并复制）：Kafka 的 advertised listener 固定为
# 127.0.0.1:19194，容器内 127.0.0.1 与宿主机不同，需在容器内把 127.0.0.1:19194 转发到网关的 19194。
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
COPY healthcheck.sh /usr/local/bin/healthcheck.sh

RUN chmod +x /aim/bin/* /usr/local/bin/entrypoint.sh /usr/local/bin/healthcheck.sh

ENV AIM_CONFIG_DIR=/aim/config \
    AIM_LOG_DIR=/aim/logs \
    AIM_BIN_DIR=/aim/bin \
    AIM_KAFKA_RELAY_LISTEN=127.0.0.1:19194 \
    AIM_KAFKA_RELAY_TARGET=172.18.0.1:19194

EXPOSE 10402 10403 10404 10405 10406 10407 10408

HEALTHCHECK --interval=10s --timeout=5s --start-period=60s --retries=3 \
    CMD ["/usr/local/bin/healthcheck.sh"]

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
