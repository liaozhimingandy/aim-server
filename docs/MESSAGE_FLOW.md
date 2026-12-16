# 消息流

本文描述 AIM 基线中消息从客户端发送到接收方可见的实际链路，以及可靠性相关改造点。

## 1. 发送路径（在线单聊）

1. 客户端经 WebSocket 发送 `sendMsg` 请求，携带 `clientMsgID`、`conversationID`、`sessionType`、`content`。
2. `aim-msggateway` 校验连接与鉴权，把请求转给 `msg-rpc`。
3. `msg-rpc`：校验好友/群成员关系、会话合法性，进入幂等与 Seq 分配逻辑（见第 3 节）。
4. 写入后消息进入 Kafka（`toRedis`、`toPG`、`toPush` 等 topic）。
5. `msgtransfer` 消费 `toPG` 落库 PostgreSQL（`messages` 表），消费 `toRedis` 更新会话与 Seq 缓存。
6. `push` 经 `msggateway` 下发在线用户；离线用户由离线推送通道处理。
7. 客户端通过 Seq 拉取历史/增量消息。

## 2. 存储语义

| 位置 | 内容 |
| --- | --- |
| PostgreSQL 19 | 消息正文（`messages` 表，按会话/块/Seq 索引）、会话、群与好友数据、Seq 水位（`seq_conversations`） |
| Redis | 会话最新 Seq、未读数、在线状态、Seq 分配缓存 |
| Kafka | 消息写入与推送的异步管道，按分区保证顺序 |

`toRedis` 与 `toPG` 使用不同的消费者组与分区策略，两者进度独立，允许短暂不一致。

## 3. Seq 分配

- 分配入口在 `msg-rpc` 发送路径，先取会话当前最大 Seq 再 +1。
- **最小安全防线**（`c490d7cb`、`dfc9743c`）：
  - 分配下界 = max(Redis 高水位, PostgreSQL 已持久化消息最大 Seq, `seq_conversations.min_seq/max_seq` 记录)，绝不低于已持久化值。
  - 检测到 Redis 与 PostgreSQL 高水位不一致时拒绝分配，返回明确错误并记录告警，不再从初始值重新开始。
  - Redis 缓存丢失时从 PostgreSQL 持久化状态恢复，而非重新从 0 分配。
- 允许 Seq 空洞（并发或失败重试时可能出现）；**不允许**复用已持久化的 Seq。
- 剩余限制：PostgreSQL `seq_conversations` 水位记录缺失需人工介入；跨分片会话的全局单调性未做额外保证。

## 4. 消费确认与重复

- `toPG`：写入失败时不提交 offset（`5c77d646`），保证不丢；代价是重放期间可能重复写入，依赖消息唯一键与幂等状态收敛。
- `toRedis`：按分区独立提交（`db956358`），单分区失败不回退其他分区，避免整批重复放大。
- 多分区下每个分区独立维护 offset 与批处理结果，错误按分区隔离。

## 5. ClientMsgID 幂等

- 业务键：`conversation_id + sender_id + client_msg_id`。
- PostgreSQL 表 `msg_idempotency`，`(conversation_id, sender_id, client_msg_id)` 唯一约束。
- 状态机：`RESERVED`（抢占）→ `SEQ_ASSIGNED`（已分配 Seq）→ `PERSISTED`（已落库）。
- 流程：
  1. `RESERVED` 抢占成功者继续分配 Seq 并写入消息；
  2. 相同键再次到达时读取已有记录：已 `PERSISTED` 直接返回原 `serverMsgID` 与 `Seq`；处于中间态则等待/复用已分配 Seq；
  3. 写入失败回退状态，允许重试复用同一个 Seq，不产生第二条业务消息。
- 已知限制：超时残留的 `RESERVED` 记录需要清理策略（当前无自动回收任务）；跨实例的极端并发依赖唯一索引冲突兜底。

## 6. 媒体消息（图片/文件）

1. 客户端先经 `third-rpc` 获取对象存储上传凭证/预签名地址，直接上传到 RustFS。
2. 上传成功后把对象 URL、大小、哈希等信息写入消息 content，按普通消息路径发送。
3. 接收方拿到 URL 后从 RustFS 下载；`publicRead=false` 时通过预签名 URL 访问。
4. 失败分支：上传中断、对象不存在（404）、凭证无权限（403）均返回明确错误码，不产生半成品消息记录。

