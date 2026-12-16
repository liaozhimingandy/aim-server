# AIM 测试环境清单（AIM_TEST_ENVIRONMENT_INVENTORY）

- 盘点时间：2026-12-11（UTC+8）
- 方式：只读。配置来自 `D:\temp\im\workspace\aim-work\config`；端口/进程来自本机实测；容器实时状态**未能核对**（Docker CLI 无响应，见第 8 节）
- 结论用途：作为 V1 系统级测试的前置环境基线，不代表容器当前一定可用

## 1. 服务端进程（实测，均在运行）

| 进程 | PID 示例 | 作用 |
|---|---|---|
| aim-api ×2 | 24536 / 27372 | HTTP API，双端口实例 |
| aim-msggateway ×2 | 6744 / 30336 | WebSocket 长连接，双实例（第二实例 `--index 1`） |
| aim-msgtransfer ×1 | 32456 | toRedis/toMongo/toPush 消费 |
| aim-push ×1 | 1748 | 在线/离线推送 |
| aim-rpc-auth | 16000 | 鉴权 |
| aim-rpc-user | 30164 | 用户 |
| aim-rpc-friend | 23380 | 好友 |
| aim-rpc-group | 15052 | 群组 |
| aim-rpc-conversation | 18856 | 会话 |
| aim-rpc-msg | 31660 | 消息 |
| aim-rpc-third | 3644 | 第三方/媒体 |

端口实测（`Test-NetConnection`）：10002=True、10001=True、10102=True、10101=True、10200=True、10300=True、10170=True。其余 RPC 端口（10220/10240/10260/10280/10320）配置存在，未逐个实测，标记 OBSERVED。

## 2. 端口映射（配置：`aim-work\config`）

| 服务 | 端口 |
|---|---|
| aim-api | 10002、10102 |
| msggateway WS | 10001、10101 |
| msggateway gRPC | 10140、10401 |
| push | 10170 |
| auth-rpc / conversation-rpc / friend-rpc / group-rpc / msg-rpc / third-rpc / user-rpc | 10200 / 10220 / 10240 / 10260 / 10280 / 10300 / 10320 |
| MinIO API / Console | 10005 / 10006 |
| MongoDB | 37117 |
| Redis | 16479 |
| Kafka | 19194 |

## 3. 基础设施（配置值；容器实时状态未核实）

| 组件 | 地址 | 说明 |
|---|---|---|
| MongoDB | `mongodb://localhost:37117/yourim_p06`，库 `yourim_p06` | 容器名 `yourim-p06-mongo`，镜像 `mongo:7.0`（历史记录） |
| Redis | `localhost:16479`，`redisMode: standalone`，db 0 | 容器 `yourim-p06-redis`，`redis:7-alpine` |
| Kafka | `localhost:19194` | 容器 `yourim-p06-kafka`，`apache/kafka:3.9.0` |
| MinIO | 内部 `localhost:10005`，外部 `http://127.0.0.1:10005`；bucket `openim`；accessKey `root`；`publicRead: false` | 容器 `yourim-p06-minio`，镜像 `aim/minio:local`（本地构建） |

Kafka Topic 与消费组（`kafka.yml`）：

| Topic | 消费组 |
|---|---|
| `toRedis` | `redis` |
| `toMongo` | `mongo` |
| `toPush` | `push` |
| `toOfflinePush` | `offlinePush` |

分区数：上一阶段记录为 `toRedis` 2 分区、`toMongo` 1 分区；本轮未能实时核对（Docker CLI 不可用），标记 OBSERVED，执行测试前需用 `kafka-topics.sh --describe` 复核。

## 4. 数据现状（历史证据，本轮未复核）

- 测试库 `yourim_p06` 集合：`msg`、`seq`、`msg_idempotency`、`conversation` 等。
- 消息集合按会话聚合：`doc_id = <conversationID>:<index>`，消息字段 snake_case（`client_msg_id`/`server_msg_id`/`seq`/`content_type`）。
- `msg_idempotency` 上次清点 35 条，全部 `PERSISTED`。
- 已知会话：`si_aim_sdk_a_aim_sdk_b`（SDK 验证）、`si_u_a_u_b`、群 `g_aim_base_1`。
- 已知异常：`conversation` 文档 `max_seq=0` 未同步；`seq` 文档存在预分配高水位（如 102）而消息最大 seq 52。

## 5. 测试账号

| 类别 | 账号 |
|---|---|
| SDK 驱动账号 | `aim_sdk_a`、`aim_sdk_b`（互为好友） |
| 协议 Harness 账号 | `u_a`、`u_b`、`u_c`、`u_d`、`imAdmin`、`5852674867` |
| 群 | `g_aim_base_1`（可复用）；`g_p06`、`g_p07c_a`、`g_p07c_b` 部分已解散，不复用 |

## 6. 测试工具

| 工具 | 路径 | 用途 | 状态 |
|---|---|---|---|
| `harness.exe` | `D:\temp\im\workspace\p06-harness\harness.exe` | 协议级：ws/send/dup/idem/offline/groupnew/media/reconnect | 预编译版硬编码 10102/10101；源码版离线无法重建 |
| `sdkdrive.exe` | `D:\temp\im\workspace\aim-work\bin\sdkdrive.exe` | 真实 SDK 调用链（386+CGO） | 可用 |
| `objtest.exe` | `aim-work\bin\objtest.exe` | 媒体对象上传/下载/哈希校验 | 可用 |
| `start-aim.ps1` | `aim-work\start-aim.ps1` | 启动 11 个服务进程 | 可用 |
| Mongo 脚本 | `aim-work\mongo-*.js` | 只读查询消息/幂等/seq | 可用（依赖 Docker） |

## 7. 磁盘与资源

- C 盘：剩余 **4.6 GB**（已用 195.4 GB）——**风险**：不足以支撑大规模日志/镜像/快照。
- D 盘：剩余 **18.0 GB**（已用 257.7 GB）——测试工作区在 D 盘，短时可支撑，长时间故障注入需先清理自有旧日志（不得全局 prune）。
- 无 GPU 需求；SDK 无 64 位 CGO 工具链（仅 32 位 MinGW gcc 6.3）。

## 8. 环境阻塞（本轮实测）

- `docker ps`、`docker exec`、`docker version` 均超过 45–180 秒无返回，Docker CLI 整体无响应；已终止挂起的 `docker.exe` 客户端并重试仍失败。
- 因此本轮**无法**核对容器运行状态、Redis 持久化配置（`appendonly`/`save`）、Kafka 分区/offset、MinIO bucket 实际内容。
- 处理建议（需人工确认，本轮不执行）：重启 Docker Desktop 或检查 WSL 引擎；重启前先确认不影响其他项目容器。未做任何容器停止/删除/重启操作。

## 9. 当前可执行测试范围（在此环境状态下）

| 范围 | 可执行性 |
|---|---|
| 账号/好友/单聊（协议或 SDK） | 可执行（服务进程在跑，端口在听） |
| 离线/多端 | 可执行（需新建账号避免旧数据干扰） |
| 群聊 | 可执行（用 `g_aim_base_1` 或新建群） |
| 媒体 | 可执行，但需先确认 MinIO 容器可用（当前未知） |
| 幂等/Seq 故障注入 | **需先恢复 Docker 控制面**；不得在状态不明时操作 Redis/Mongo |
| 服务重启/依赖恢复 | 需 Docker 可用 |
| 多平台 | Android/iOS 无工具链，BLOCKED；WASM 需另行准备 |

## 10. 归属与安全

- 现有容器均以 `yourim-p06-*` 命名，属 AIM 隔离环境的历史命名；`searxng` 为其他用途，禁止改动。
- 本清单不构成“环境可用”结论；系统测试执行前必须重新盘点并记录容器 ID、卷、端口占用。
