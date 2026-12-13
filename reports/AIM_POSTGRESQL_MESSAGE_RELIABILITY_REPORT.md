# AIM PostgreSQL 消息可靠性报告（Seq / 幂等 / 事务边界）

范围：只有 Seq 持久化与 ClientMsgID 幂等已切到 PostgreSQL 并经真实实例验证；消息表写入（`messages`）已实现但未接入发送链路，Kafka 确认语义未改造。本报告如实标注每项状态。

## 1. ClientMsgID 幂等（已切换，已验证）

表 `msg_idempotency`：
- 主键 `idempotency_key = conversation_id|sender_id|client_msg_id`
- 唯一约束 `(conversation_id, sender_id, client_msg_id)`

并发安全来自数据库唯一约束，不依赖“先查再插”：
- `Reserve`：`insert ... on conflict (idempotency_key) do nothing`，用 `rowsAffected` 判定是否本次抢占；冲突时读回既有记录。
- 租约接管：`RESERVED` 超过 60s 时用条件 `update ... where status='RESERVED' and create_time < now-lease ... returning` 原子接管，只有一个请求成功。
- `SetSeq`：UPSERT 写 seq 并转 `SEQ_ASSIGNED`，但 `PERSISTED` 状态不会被回退。
- `MarkPersisted`：转 `PERSISTED`。
- `Release`：仅删除 `RESERVED` 且 `server_msg_id` 匹配的记录，避免误删被接管后的新记录。

实测（真实 PG19 + 运行中的 AIM）：
- `V1_idem_replay`：同一 clientMsgID 发送 3 轮，返回同一 serverMsgID `92150c8c32ea528147776d5d181ac735`，PASS。
- `V1_idem_concurrent`：5 并发同 clientMsgID，唯一 serverMsgID 1 个 `ab06f02b5d7c23ee2451423bdad91a73`，PASS。
- 数据库核对：两条记录 `status=PERSISTED`，seq 分别为 1、2。

## 2. Seq 安全（已切换，存在混合期风险）

表 `seq_conversations(conversation_id pk, max_seq, min_seq, updated_at)`。

规则：
- `Malloc`：事务内先 `insert ... on conflict do nothing` 建行，再 `select max(seq) from messages` 取已持久化高水位，`select ... for update` 锁高水位行，若 `max_seq < persisted` 直接报错拒分配，否则 `max_seq += size`。
- `SetMaxSeq`：`on conflict do update set max_seq = greatest(...)`，永不回退。
- `GetMinSeq/SetMinSeq` 对称实现。

已测：预分配递增、`SetMaxSeq` 只增不减、持久化高水位高于文档高水位时拒绝分配（3 个用例通过）。

**未解决风险**：`max(seq)` 取自 `messages` 表，而当前消息实际写在 Mongo。切换初期 `messages` 为空，PG 高水位从 0 起算，导致测试会话 `si_u_a_u_b` 被分配 seq 1/2（Mongo 已用到 295），即真实发生了一次 seq 复用（测试数据）。导入 `seq` 基线后高水位恢复 295。

结论：Seq 与消息存储必须同批切换，或切换前强制 `-mode seq` 导入并校验 `PG 高水位 >= Mongo 高水位 >= messages.max(seq)`，否则不允许启用 PG Seq。

## 3. 行式消息表（已实现，未接入运行时）

`messages` 表写入策略：
- 批量事务写入；`on conflict (server_msg_id) do nothing` 只吸收 Kafka 重放/重复投递。
- 同会话 `seq` 复用会命中 `unique (conversation_id, seq)` 并报错终止事务（已测）。

当前状态：`toMongo` 消费者与消息读写仍写 Mongo 文档模型，`messages` 表仅由迁移工具和测试写入。因此“消息持久化成功才算消费成功”“Offset 不得提前提交”等语义尚未在 PG 链路上生效。

## 4. 事务边界现状

| 操作 | 当前后端 | 事务保证 |
|---|---|---|
| 幂等占位 | PostgreSQL | 单条唯一约束插入，天然并发安全 |
| Seq 分配 | PostgreSQL | 单事务：建行 + 读持久化高水位 + 行锁 + 自增 |
| 消息记录插入 | MongoDB（运行时）/ PostgreSQL（工具与测试） | PG 侧为批量事务 |
| 会话高水位更新 | MongoDB | 未迁移 |
| 幂等状态更新 | PostgreSQL | 单语句条件更新 |

跨库问题：Redis Seq 缓存与 PG 高水位不具原子性，本次未实现“预分配区间 + 已分配未持久化”补偿逻辑；Redis 丢失后的恢复仍依赖 `SetMaxSeq` 调用方回填。

## 5. Kafka 链路

未改造。`toMongo` 消费者仍写 Mongo；`toRedis`、`toPush`、Batcher、DLQ、Offset 提交机制未变更。因此以下要求尚未满足：

- PG 写入失败不得提前提交 Offset
- 批量写入失败可定位具体记录
- 毒消息与 DLQ 保留原始消息
- 推送成功不等于持久化成功

## 6. 结论

可靠性链路中“幂等 + Seq 持久化”已在 PG 落地并通过真实测试；消息持久化与 Kafka 确认仍未迁移。该项直接决定 **PARTIAL** 判定。
