# 本地 MinIO 镜像（离线构建）
# 背景：宿主机 Windows 原生 MinIO 进程无法被 Docker 容器访问
#      （Docker Desktop 的 host 网络只能看到 VM 回环与已发布端口，看不到 Windows 宿主上的原生进程）。
#      为了让 RPC 整合容器的 rpc-third 能连上对象存储，把 MinIO 也放进容器，端口与数据目录保持不变。
FROM alpine:latest

COPY minio /usr/local/bin/minio
RUN chmod +x /usr/local/bin/minio

EXPOSE 10005 10006
ENTRYPOINT ["/usr/local/bin/minio", "server", "/data", "--address", ":10005", "--console-address", ":10006"]
