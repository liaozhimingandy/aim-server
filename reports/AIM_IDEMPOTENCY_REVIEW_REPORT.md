# AIM 幂等机制专项审查报告（AIM_IDEMPOTENCY_REVIEW_REPORT）

- 审查时间：2026-12-11，只读审查，未修改代码
- 代码版本：`aim-server` HEAD `ae7fae40`（v0.1.0 基线之上仅文档提交）
- 涉及代码：
  - `internal/rpc/msg/send.go:34-57`（占位与重复返回）
  - `pkg/common/storage/database/mgo/msg_idempotency.go`（Reserve/Get/SetSeq/MarkPersisted）
  - `pkg/common/storage/controller/msg_transfer.go:238-326`（Seq 分配时复用、持久化后置位）
  - `internal/msgtransfer/online_msg_to_mongo_handler.go:68-104`
  - `pkg/common/storage/model/msg_idempotency.go`

## 1. 实现摘要

1. **业务键**：`_id = conversationID + "|" + senderID + "|" + clientMsgID`（`msg_idempotency.go:28-30`），以 `_id` 天然唯一。
2. **占位时机**：`SendMsg` 三种会话路径在 `MsgToMQ` 之前调用 `reserveIdempotency`（`send.go:88/173/215`）。`MsgFrom=SysMsgType` 跳过幂等（服务端代发场景）。
3. **幂等记录初始状态**：`RESERVED`，保存 serverMsgID、sendTime、createTime。
4. **重复命中**：`InsertOne` 撞唯一键 → `Get` 现有记录 → 直接返回 `SendMsgResp{ServerMsgID, ClientMsgID, SendTime}`，**不再生产 Kafka**（`send.go:49-56`）。
5. **租约接管**：`RESERVED` 超过 60s（`reservedLease`）→ 条件更新 `server_msg_id/send_time/create_time`，接管者视为 `created=true` 继续处理（`msg_idempotency.go:59-85`）。
6. **Seq 分配**：toRedis 消费者 `BatchInsertChat2Cache` 先读幂等记录，`seq>0` 直接复用；否则计入 `allocCount`，统一 `Malloc`，写 Redis 消息缓存后再 `SetSeq`（状态 → `SEQ_ASSIGNED`）。
7. **PERSISTED**：toMongo 消费者写 Mongo 成功后调用 `MarkMsgIdempotencyPersisted`（`online_msg_to_mongo_handler.go:85`）。
8. **协议限制**：`SendMsgResp` 无 seq 字段（`protocol@v0.0.73-alpha.12 msg.pb.go:388-396`），因此“返回原 Seq”在协议层不可表达；Seq 由后续同步/消息拉取获得。

## 2. 逐项检查

| 检查项 | 结论 | 说明 |
|---|---|---|
| ClientMsgID 唯一键 | PASS | `_id` 字符串唯一，Mongo 主键保证 |
| 幂等记录创建时机 | PASS | Kafka 生产前创建，能拦截并发重复 |
| Seq 分配时机 | PASS（架构上） | 在 toRedis 消费阶段，先查幂等再分配 |
| ServerMsgID 生成与复用 | 部分 | 首次由 `encapsulateMsgData` 生成；重复返回记录值；**租约接管会改写 serverMsgID** |
| 持久化成功后状态变化 | PASS | 写 Mongo 成功 → `PERSISTED`；失败保持 `SEQ_ASSIGNED` 并重投 |
| 记录与消息关联 | 弱 | 仅靠 `(conv,sender,clientMsgID)` + `seq` 字段；消息集合无反向唯一约束（不同 seq 可写同 clientMsgID） |
| 并发请求原子性 | 部分 | 占位靠唯一键原子；但 Seq 分配与占位不在同一事务，且 RESERVED 重复会“假成功” |
| 写库成功但响应丢失后重试 | 基本 PASS | 记录已 PERSISTED，重试返回原 serverMsgID/SendTime，不重复生产；Seq 不在响应中，但消息仍在 Mongo 中唯一一条 |
| 持久化失败后的恢复 | 部分 | `SEQ_ASSIGNED` 重投复用 Seq；但若 toRedis 生产成功而 toMongo 永久失败，消息停留在 Redis 缓存，Mongo 缺失，无 DLQ/扫描 |
| 记录长期停留 RESERVED/SEQ_ASSIGNED | **存在** | 生产 Kafka 失败或进程崩溃会留下 RESERVED；Mongo 永久失败会留下 SEQ_ASSIGNED；无清理任务 |

## 3. 关键故障场景推演

### 场景 A：写库成功但响应丢失（任务书关注场景）

时序：占位 RESERVED → Kafka(toRedis) → 分配 seq → 缓存 → Kafka(toMongo) → Mongo 写入 → PERSISTED → **响应丢失** → 客户端用原 ClientMsgID 重试。

结果：

- 重试命中 PERSISTED 记录 → 返回**原 serverMsgID**、原 sendTime；不再生产；
- Mongo 只一条业务消息、Seq 不变；
- 不会产生重复推送（toPush 只在首次 toRedis 处理时生产）；
- 但响应中**没有 Seq**（协议限制），客户端需通过同步获得。

**判定：PASS（在当前协议能力内）**。证据：上一轮 3 轮重复/5 并发实测均只产生 1 条消息、1 个 serverMsgID。

### 场景 B：占位后 Kafka 生产失败（未被测试覆盖，风险高）

时序：InsertOne RESERVED → `MsgToMQ` 返回失败 → RPC 向客户端返回错误，**记录未删除**。

后果 1：客户端在 60s 内用同一 ClientMsgID 重试 → 命中 RESERVED → 直接返回“成功 + 原 serverMsgID”，**但该消息从未进入 Kafka**，永久丢失；客户端认为发送成功。
后果 2：无人重试时，该记录永久停留 RESERVED（无清理）。

**判定：FAIL（消息可静默丢失）**。这是当前实现最严重的幂等缺口。

### 场景 C：占位后进程崩溃（Kafka 已生产成功）

记录永久 RESERVED（无 seq）。60s 后客户端重试 → 租约接管，**serverMsgID 被替换为新值**，重新生产一条 Kafka 消息；原消息可能已在 Kafka 中并已分配 seq/写入 Mongo（若 toRedis 消费成功）。于是同一 ClientMsgID 可能对应两条消息（不同 seq、不同 serverMsgID）。toRedis 幂等查询只看 `seq>0`，若原记录已被接管为新 serverMsgID 且 seq 已写入，则第二次消费会复用同一 seq 并覆盖写入（同 seq 重复写 → `Create` 撞 `_id` 跳过），可收敛为一条；但若时序错开（第一次 SetSeq 与第二次查询交错），仍可能两条。

**判定：PARTIAL/FAIL（存在重复窗口）**。

### 场景 D：toRedis 消费成功写缓存、`SetSeq` 前崩溃

幂等记录 RESERVED（seq=0），Kafka offset 未提交 → 重放 → `BatchInsertChat2Cache` 见 seq=0 → 再次 `Malloc` → **第二次 Seq 分配**，同一 ClientMsgID 两条消息（两个 seq）。这正是 Seq 门禁报告中的 I3 反例。

### 场景 E：toMongo 永久失败

消息已在 Redis 缓存（对在线可见），Mongo 缺失，幂等停留 SEQ_ASSIGNED；Kafka 持续重投，最多重试 3 次后 abort claim（offset 不提交）→ 分区阻塞/反复重投。无 DLQ，最终可能长期卡住该分区，且离线用户拉不到该消息。

## 4. 状态机覆盖

```
RESERVED ──(Kafka生产+toRedis分配seq)──> SEQ_ASSIGNED ──(Mongo写入成功)──> PERSISTED
   │                                          │
   └─(生产失败/崩溃，无清理)                    └─(Mongo永久失败，无清理)
```

- 无 `FAILED` 终态，无 TTL 清理，无补偿任务。
- `RESERVED` 租约仅 60s，接管会改写 serverMsgID，破坏“原 ServerMsgID”语义。
- 状态推进不在同一事务/同一存储（Mongo 记录 + Redis 缓存 + Kafka），跨系统无原子性。

## 5. 结论与最小修复建议（不实施）

**幂等闭环结论：PARTIAL** —— “重复请求不产生第二条消息”在主路径成立（实测），但存在两个明确缺口：

1. **RESERVED 假成功 → 消息静默丢失**（场景 B）；
2. **写缓存与 SetSeq 之间的重放窗口 → 二次 Seq 分配/重复消息**（场景 D）。

建议（按优先级）：

1. 重复请求命中 `RESERVED` 时**不要返回成功**：返回“处理中，请稍后重试”错误，或短轮询等待 `SEQ_ASSIGNED/PERSISTED`（带超时）。
2. Kafka 生产失败时**删除或标记 FAILED** 占位记录，允许真正的重试重新生产。
3. `SetSeq` 与缓存写入合并/前置（先占 Seq 再写缓存，或同 Lua 事务），消除场景 D 窗口。
4. 租约接管**保留原 serverMsgID**，不替换，避免同一 ClientMsgID 两个 serverMsgID。
5. 增加 `RESERVED/SEQ_ASSIGNED` 超时清理与告警（不实现完整 DLQ，至少可观测）。
6. toRedis 侧对重复记录增加“seq 已存在但消息未在缓存”的补偿写。

## 6. 未验证事项

- 场景 B/C/D 的故障注入（本轮只读，未执行）；
- 幂等记录与消息集合之间无数据库级唯一约束，需在系统测试中专项验证；
- 多分区下同 ClientMsgID 的并发消费（toRedis 若多分区同 key 会路由同一分区，风险较低，但未实测）。

## 7. 修订记录（2026-12-11，修复后复核）

- 本节为对第 5 节结论的更新，上文保留为审查时（HEAD `ae7fae40`）的历史快照；修复提交 `31d047d8`，详见 `AIM_SEQ_IDEMPOTENCY_FIX_REPORT.md`。
- 建议 1（RESERVED 不假成功）已实现：命中 RESERVED 先等待（8×100ms，可被 ctx 取消）读取最新状态；仍为 RESERVED 则返回可重试错误 `message with the same clientMsgID is still being processed, retry later`。
- 建议 2（生产失败释放占位）已实现：`MsgIdempotency.Release` 条件删除（`status=RESERVED` 且 `server_msg_id` 与本次一致），单聊/群聊/通知三条生产失败路径均调用。
- 建议 3（SetSeq 前置）已实现：`BatchInsertChat2Cache` 先 `SetSeq` 再写缓存，失败整体报错。
- 实测：`-stage dup` 两次同 CID 返回同一 serverMsgID；`-stage idem` 3 轮重放与 5 并发均返回同一 serverMsgID 且无错误；Mongo 中每条 CID 仅一条消息、seq 与幂等记录一致。停 Kafka 后客户端收到明确错误、`status=RESERVED` 记录数为 0；恢复 Kafka 后重跑通过。
- 未修：建议 4（租约接管保留原 serverMsgID，ID-02）、建议 5（超时清理，ID-03）、建议 6（补偿写）、消息集合唯一约束（ID-04）。
- **幂等闭环结论更新为 `P0_FIXED_PARTIAL`**：RESERVED 假成功与二次 Seq 分配已消除；ID-02/03/04 仍 OPEN。
- 客户端影响：并发重复请求在首个请求完成前会收到 errCode=500 的“处理中”错误，SDK 需以同一 ClientMsgID 重试；未验证 SDK 侧错误码映射与自动重试。
