# AIM Server 架构

本文档描述 `aim-server` 当前代码结构（分支 `feature/postgresql-19-migration`），仅记录已落地能力，设计中的能力单独标注。MongoDB 已彻底移除，PostgreSQL 19 是唯一业务数据库。

## 1. 总体拓扑

```
                        ┌──────────────┐
   App / SDK ──HTTP────▶│  aim-api  │──gRPC──┐
        │               └──────────────┘        │
        │                                       ▼
        │ WS            ┌──────────────────┐  ┌──────────────────────────────────────┐
        └──────────────▶│ aim-msggateway│─▶│ 8 × RPC (auth/user/friend/group/     │
                        └──────────────────┘  │ qr/conversation/msg/third)           │
                               ▲              └──────────────────────────────────────┘
                               │ push                 │            │
                        ┌──────────────┐              ▼            ▼
                        │  aim-push │        PostgreSQL 19   Redis
                        └──────────────┘
                               ▲
                        ┌──────────────────┐      ┌───────┐
                        │ aim-msgtransfer│◀────│ Kafka │
                        └──────────────────┘      └───────┘
                               │
                               ▼
                        PostgreSQL 19 / Redis（消息落库、会话 Seq 更新）
```

- **aim-api**：HTTP 对外接口，鉴权后转发到各 RPC；同时暴露 Prometheus 发现接口。
- **aim-msggateway**：WebSocket 长连接接入，负责客户端连接、心跳、消息下发。
- **aim-msgtransfer**：Kafka 消费者，把消息写入 PostgreSQL（`toPG`）并更新 Redis 会话/Seq 缓存（`toRedis`）。
- **aim-push**：在线推送（经 gateway）与离线推送（第三方通道）。
- **aim-crontask**：定时任务（消息清理、状态巡检等）。
- **8 × RPC**：auth、user、friend、group、qr、conversation、msg、third，均为独立 gRPC 服务进程；`aim-rpc-qr` 负责二维码邀请凭证与好友/入群业务协调，`aim-api` 通过 gRPC 调用，不直接访问 QR 数据表。

## 2. 代码分层

| 目录 | 职责 |
| --- | --- |
| `cmd/` | 各服务 `main` 入口，负责配置加载、日志、服务启动与优雅退出 |
| `internal/api/` | HTTP 路由、参数校验、鉴权中间件、RPC 客户端调用 |
| `internal/msggateway/` | WS 连接管理、上下行消息编解码、心跳、多端登录 |
| `internal/msgtransfer/` | Kafka 消费、批处理、PostgreSQL/Redis 写入 |
| `internal/push/` | 推送路由、在线推送、离线推送 provider |
| `internal/rpc/` | 各独立 RPC 的业务实现（auth/user/friend/group/conversation/msg/third/qr） |
| `internal/api/qr.go` | QR HTTP `/qr/*` 入口，直接通过 `pbqr.QRClient` 调用 `aim-rpc-qr` |
| `internal/crontask/` | 定时任务 |
| `pkg/common/` | 配置、日志、错误码、静态服务发现、上下文工具 |
| `pkg/mq/` | Kafka 生产者/消费者封装 |
| `pkg/common/storage/` | PostgreSQL（`database/pg`）/ Redis / RustFS(S3) 访问层，包含 QR 邀请凭证模型、仓储与 Token 缓存 |

## 3. 关键改造（AIM 基线已包含）

1. **静态服务发现**（`a5f16a37`）
   - 位置：`pkg/common/discoveryregister/static/static.go`
   - 机制：读取 `discovery.yml` 中 `discovery.enable: static` 与 `services` 映射，校验 `host:port` 完整性，使用 gRPC `direct:///` resolver 直连，缺服务时启动即失败。
   - 影响：运行期不再依赖 etcd；RPC 接口、protobuf 未变。
2. **Kafka 消费确认可靠性**（`db956358`）
   - `toRedis` 改为按分区独立提交 offset，失败分区不提交，避免整批回退造成的重复消费放大。
   - `toPG` 写入失败时保留 offset（`5c77d646`），由重试/重放补齐。
3. **Seq 最小安全防线**（`c490d7cb`、`dfc9743c`）
   - 分配前以 PostgreSQL 已持久化消息的最大 Seq 作为下界，禁止回退分配；检测 Redis 高水位与 PG 最大 Seq 不一致时拒绝分配并报警。
4. **ClientMsgID 幂等**（`ac7a14fb`）
   - `msg_idempotency` 表以 `(conversation_id, sender_id, client_msg_id)` 唯一约束，状态机 `RESERVED → SEQ_ASSIGNED → PERSISTED`，在 Seq 分配前拦截重复请求。
5. **RPC 单容器部署**（`649c1743`）
   - `deploy/aim-rpc-consolidation/`：一个容器内以进程管理方式运行七个 RPC 可执行文件，端口 10402–10408，整体健康检查与故障上报。
   - 仅部署形态变化，RPC 服务名、端口、gRPC 接口、服务发现配置未变。
6. **MongoDB → PostgreSQL 19 迁移**（本分支）
   - 删除 `pkg/common/storage/database/mgo`、`storage/store`、mongo 部署清单与 `mongodb.yml`。
   - 新增 `pkg/common/storage/database/pg`（DAO + 事务 + 迁移 SQL），消息以 `messages` 行存储，Seq 水位存于 `seq_conversations`，离线消息与历史消息查询均为 SQL。
7. **QR 邀请凭证模块独立进程**（`036d098`）
   - 协议：`third_party/aim-protocol/qr/qr.proto`（服务 `aim.qr.QR`）；进程入口：`cmd/aim-rpc/aim-rpc-qr`，默认端口 10340。
   - 代码：`internal/rpc/qr/` 按 RPC 模块组织（`qr.go / service / friend / group / adapters / protocol`）；`internal/api/qr.go` 直接通过 `pbqr.QRClient` 调用；存储模型/仓储位于 `pkg/common/storage/{model,database,database/pg}`，Token 缓存位于 `pkg/common/storage/cache/{,redis}`。
   - 存储：迁移 `0015_qr_invite.sql` 新增 `im_invite_code`、`im_invite_usage`（及预留的 `im_group_ban`）；数据库只存 `SHA256(token)`；共享 PostgreSQL 连接池与事务封装。
   - 一致性：PG 事务内原子预占次数 + 跨 RPC 失败退款补偿；个人邀请 Token 复用缓存在既有 Redis 中（多实例共享、重启不丢失，Redis 异常时降级为轮换）。

## 4. 尚未实现 / 不在本基线

- DLQ 与消费失败恢复扫描（仅有 offset 保留与重放能力）。
- 消息状态全量一致性对账（C6 范围）。
- 多租户、集群编排、Kubernetes 部署清单。
- PostgreSQL 分库分表与跨分片 Seq 全局单调性保证。
