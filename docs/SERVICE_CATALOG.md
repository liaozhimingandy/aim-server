# 服务目录

基线（`649c1743`）中的全部可执行入口，以及隔离测试环境使用的端口。默认端口来自各 `aim-*.yml`，隔离环境做了固定化（便于脚本化验证）。

| 服务 | 入口 | 默认端口 | 隔离环境端口 | 依赖 |
| --- | --- | --- | --- | --- |
| aim-api | `cmd/aim-api` | HTTP 10002 | HTTP 10102 | 全部 RPC、Redis |
| aim-msggateway | `cmd/aim-msggateway` | WS 10001 / gRPC 10140 | WS 10101 / gRPC 10401 | auth、user、msg、push、Redis、Kafka |
| aim-msgtransfer | `cmd/aim-msgtransfer` | 无监听 | 无监听 | Kafka、PostgreSQL、Redis |
| aim-push | `cmd/aim-push` | 10170 | 10170 | gateway、user、conversation、third |
| aim-crontask | `cmd/aim-crontask` | 无监听 | 未常驻 | PostgreSQL、Redis、Kafka |
| auth-rpc | `cmd/aim-rpc/aim-rpc-auth` | 10200 | 10402 | Redis、PostgreSQL、user |
| conversation-rpc | `cmd/aim-rpc/aim-rpc-conversation` | 10220 | 10403 | PostgreSQL、Redis、msg |
| friend-rpc | `cmd/aim-rpc/aim-rpc-friend` | 10240 | 10404 | PostgreSQL、Redis、user、msg |
| group-rpc | `cmd/aim-rpc/aim-rpc-group` | 10260 | 10405 | PostgreSQL、Redis、conversation、msg、user |
| msg-rpc | `cmd/aim-rpc/aim-rpc-msg` | 10280 | 10406 | PostgreSQL、Redis、Kafka、conversation |
| third-rpc | `cmd/aim-rpc/aim-rpc-third` | 10300 | 10407 | RustFS(S3)、PostgreSQL、Redis |
| qr-rpc | `cmd/aim-rpc/aim-rpc-qr` | 10340 | 10340 | PostgreSQL、friend、group、user |
| user-rpc | `cmd/aim-rpc/aim-rpc-user` | 10320 | 10408 | PostgreSQL、Redis、friend、group |

## 端口分配规则（隔离环境）

- 10xxx：服务对外/对内主端口
- 104xx：RPC 固定段（10402–10408，对应 auth→user）
- 12xxx：Prometheus 指标端口（隔离环境基本关闭）
- RustFS：10005（S3 API）/ 10006（Console）
- PostgreSQL：15432，Redis：16479，Kafka：19194

## 单容器 RPC 集成

`deploy/aim-rpc-consolidation` 把上表 10402–10408 的七个基础 RPC 合并到一个容器：

- 容器内进程名与可执行文件一一对应，日志带服务前缀。
- 对外仅发布 10402–10408，服务名与 gRPC 接口不变。
- 健康检查逐服务探测，任一必要 RPC 失败即整体 unhealthy。

> 当前基线还包含独立的 `aim-rpc-qr`（`qr`，默认 10340），由 `start-config.yml` 单独拉起；QR 模块架构、HTTP/gRPC 接口与错误码详见 [`internal/rpc/qr/README.md`](../internal/rpc/qr/README.md)。

## 服务发现

所有 RPC 客户端通过 `config/discovery.yml` 的 `static.services` 解析地址，键名与服务名一致：`auth`、`user`、`friend`、`group`、`conversation`、`msg`、`third`、`qr`、`push`、`messageGateway`。缺任一键时启动即失败，不会静默降级。

