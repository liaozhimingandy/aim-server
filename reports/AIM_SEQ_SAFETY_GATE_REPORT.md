# AIM Seq 安全门禁审查报告（AIM_SEQ_SAFETY_GATE_REPORT）

- 审查时间：2026-12-11（UTC+8），只读审查，未修改任何业务代码
- 仓库：`aim-server`，分支 `main`，HEAD `ae7fae408390e949950f5f60c77ada7ebfc51b26`，工作区干净（0 项改动）
- 基线标签：`v0.1.0` → `8258b8b1918ca9c3c112eee1ad4bba1724010273`（标签未移动）
- 审查对象代码版本即 HEAD，以下行号均指该 Commit
- 环境：AIM 隔离测试环境（`yourim_p06`），审查期间 Docker CLI 无响应，未能执行新的 Redis/Mongo 读操作；历史证据来自本轮之前的实测与本次源码追踪

## 0. 结论先行

**SEQ_UNSAFE**

发现一条明确的 Seq 回退/复用路径：**Redis 中 `MALLOC_SEQ:<conversationID>` 的 `CURR` 若因恢复/主从切换而回退到旧值，分配器会直接在该旧值上继续分配，不会与 MongoDB 的 `max_seq` 或已持久化消息做任何比对**，因此可能把已使用过的 Seq 再次分配给新消息。另有两条次要风险：Kafka toRedis 重放窗口内可二次分配 Seq；MongoDB 快照回退 + 进程重启后，进程内 `knownMax` 丢失，防线不生效。

需要强调：**“删除 Redis Key”并不可怕**（Key 缺失时走 Mongo 重建，方向安全）；真正危险的是 **Key 存在但值变旧**（Redis 备份恢复、AOF/RDB 回滚、主从延迟切换）。

## 1. 代码路径与语义

### 1.1 分配入口

| 层 | 位置 | 作用 |
|---|---|---|
| toRedis 消费者 | `internal/msgtransfer/online_history_msg_handler.go:259` | `BatchInsertChat2Cache` 分配/复用 Seq，写 Redis 消息缓存 |
| 缓存层 | `pkg/common/storage/controller/msg_transfer.go:238-313` | 幂等查询 → `seqConversation.Malloc` → 写缓存 → `SetSeq` |
| Redis 实现 | `pkg/common/storage/cache/redis/seq_conversation.go:364-419` | Lua 原子分配，缺 Key 时向 Mongo 申请块 |
| Mongo 实现 | `pkg/common/storage/database/mgo/seq_conversation.go:139-167` | `$inc max_seq` 原子块分配，返回块首 Seq |
| Key 命名 | `pkg/common/storage/cache/cachekey/seq.go:4,12` | `MALLOC_SEQ:<conversationID>` |

> 注意：`SendMsg`（`internal/rpc/msg/send.go`）只做幂等占位与 Kafka 生产，**不分配 Seq**。Seq 在 toRedis 消费阶段才分配，因此 `SendMsgResp`（协议 `SendMsgResp` 只有 serverMsgID/clientMsgID/sendTime，无 seq 字段）无法返回 Seq。

### 1.2 Redis 哈希语义

`MALLOC_SEQ:<conv>` 是 hash：

- `CURR`：**已分配到的最后一个 Seq**（下一个待分配 = CURR+1）
- `LAST`：本次从 Mongo 预分配块的**块尾**
- `TIME`：最近一次分配时间戳
- `LOCK`：块耗尽时的抢占锁（`pkg/common/storage/cache/redis/seq_conversation.go:257-297`）

Lua 分配（`:250-307`）：

1. Key 不存在 → 返回状态 1，调用方请求 Mongo 新块；
2. 存在但无 LOCK 且 `CURR+size <= LAST` → `HSET CURR=CURR+size`，返回旧 `CURR`；
3. `CURR+size > LAST` → 加 LOCK、`CURR=LAST`，返回状态 3，调用方申请新块；
4. 存在 LOCK → 状态 2，等待重试。

`mallocTime`（`:369-419`）：

- 状态 1（Key 缺失）：`mgo.Malloc(conv, size + mallocSize)`；单聊 `mallocSize = 50`，群聊 `= 100`（`:350-362`）；随后 `setSeqRetry(CURR=seq+size, LAST=seq+mallocSize)`。
- 状态 3（块耗尽）：再次 `mgo.Malloc`；若 Mongo 返回的块首 == 缓存 `LAST`，则继续用旧块剩余区间；否则记录告警并使用新块。这一分支是**多实例安全的块切换逻辑**。
- `size=0`（`GetMaxSeq`）：只读 `CURR/LAST`，不回源。

Mongo 块分配（`mgo/seq_conversation.go:139-167`）：`$inc max_seq=size`，返回 `lastSeq - size`（即上一块尾，作为本块起点），`$max` 只用于 `SetMaxSeq` 路径（`:118-137`），**`Malloc` 路径使用 `$inc`**。

### 1.3 单一会话的实际数值（历史证据）

- 会话 `si_aim_sdk_a_aim_sdk_b`：删除 `MALLOC_SEQ` 后，下一条消息 seq=52；Redis 重建为 `CURR=52 / LAST=102`；Mongo `seq` 文档 `max_seq=102`；消息集合该会话有效消息最大 seq=52。
- 反推：分配前 Mongo `max_seq=51`，`mgo.Malloc(51)` → 块 `[52..102]`，消息 seq=52，`CURR=52/LAST=102`。
- 结论：**“102 vs 52”不是数据不一致，而是“块已预留、消息只用了一条”的正常预分配现象**（上一轮报告把它描述为异常，本次修正）。这属于允许的空洞。

## 2. 场景分析（Key 丢失 vs 值回退）

| 场景 | 分配起点 | 是否可能复用 | 结论 |
|---|---|---|---|
| Key 被删除 | 走状态 1：Mongo `max_seq` 之上开新块 | 否（除非 Mongo 也回退） | 安全 |
| Redis 整个实例清空/重建 | 所有会话 Key 缺失 → 全部回源 Mongo | 否 | 安全 |
| Redis 全量 RDB/AOF 恢复到旧时间点 | 旧 `CURR` 直接继续分配 | **是**，旧 CURR 之后的已用 Seq 会被再次分配 | **不安全** |
| 单 Key 从备份恢复为旧值 | 同上，且完全无感知 | **是** | **不安全** |
| 主从切换/故障转移到落后副本 | 从库 `CURR` 落后，被提升后继续分配 | **是** | **不安全** |
| AOF everysec 崩溃丢最后 1s 写入 | `CURR` 少若干，继续分配 | **是** | **不安全** |
| Key 存在但 `CURR > LAST`（写坏） | 状态 3 触发 Mongo 新块，`lastSeq != seq` 时用新块 | 否 | 安全并告警 |
| 多实例同时分配 | Lua 原子；块耗尽时 Mongo `$inc` 原子 | 否 | 安全 |
| Mongo `seq` 文档被删 | 缺失时用已持久化消息最大 seq 重建（`ensureSeqHighWatermark`） | 仅当持久化消息本身缺失时 | 基本安全 |
| Mongo 文档 `max_seq` 被回写为小值 | 同进程内 `knownMax` 拦截；**进程重启后 `knownMax` 为空**，只比较 `persisted`（也随快照回退） | 快照整体回退时**是** | 不安全（灾难恢复场景） |

**核心缺陷位置**：`pkg/common/storage/cache/redis/seq_conversation.go:364-419`（`mallocTime`）。只有状态 1/3 会走 `s.mgo.Malloc`；状态 0 直接信任 Redis 中的 `CURR`。代码中**没有任何“CURR 不得低于持久化高水位”的校验**，也没有 Key 的版本/世代标识来区分“新 Key”和“被回滚的旧 Key”。

## 3. 关键问题逐条回答

| 问题 | 回答 | 依据 |
|---|---|---|
| 已分配的 Seq 是否可能再次分配？ | **可能**（Redis 值回退场景） | `seq_conversation.go:379-389` 状态 0 直接使用 CURR；无 Mongo 比对 |
| Redis 完全丢失后能否从持久化状态恢复安全起点？ | 能（Key 缺失路径从 Mongo `max_seq` 建块） | `:382-389` + `mgo:139-167` |
| 预分配块内未使用的 Seq 是否允许永久空洞？ | 允许；Key 丢失后旧块剩余区间被永久放弃 | 设计如此；`LAST` 只用于块内判断 |
| 已分配但未持久化的 Seq 是否允许永久空洞？ | 允许；不会因此复用（除非 Redis 回退） | toRedis 分配后即写缓存；Mongo 写入失败时重投复用原 Seq |
| MongoDB `max_seq` 是否会回退？ | 正常路径不会（`$inc`/`$max`）；**快照恢复/人工回写会** | `mgo:118-137, 150-154` |
| Redis 恢复是否可能低于已分配 Seq？ | **可能**（旧备份/落后副本） | 见第 2 节 |
| 消息最大 Seq、Seq 文档、Redis CURR 是否存在安全不变量？ | **不存在显式不变量**：三者允许 `CURR <= max_seq` 且消息最大 < `max_seq`；但没有 `CURR >= 消息最大` 的强制校验 | 代码审查 |
| Kafka 重放是否可能触发第二次 Seq 分配？ | **可能**：若首次消费在“写缓存成功、`SetSeq` 未成功”之间崩溃，幂等记录仍为 RESERVED/seq=0，重放会重新 `Malloc` | `msg_transfer.go:247-311` |
| ClientMsgID 幂等是否覆盖所有重试路径？ | **不完全**（见幂等专项报告） | `send.go:34-57` |
| 系统是否有实际防线阻止回退和复用？ | **部分**：缺 Key 重建、`persisted < max_seq` 拒绝、进程内 `knownMax`；**缺少 Redis 值回退防线** | 见第 4 节 |

## 4. 安全不变量核对

| 不变量 | 是否成立 | 说明/反例 |
|---|---|---|
| I1 已使用的 Seq 不再分配 | **不成立** | 反例：Redis 恢复旧备份 → `CURR` 落后 → 继续分配已用 Seq（无任何检测） |
| I2 Redis 恢复后起点不低于已用高水位 | **不成立** | 状态 0 路径不比对 `CURR` 与 Mongo/消息最大 Seq |
| I3 Kafka 重放不二次 Malloc | **不成立（窄窗口）** | 写缓存与 `SetSeq` 之间的崩溃窗口；重放时幂等记录 seq=0 → 重新分配 |
| I4 持久化失败只造成空洞、不复用 | 成立 | 已分配 Seq 记录在 `msg_idempotency.seq`，重投复用 |
| I5 幂等重试返回原 ServerMsgID、不新建消息、不重分配 Seq | 部分成立 | PERSISTED/SEQ_ASSIGNED 返回原 serverMsgID 且不再生产；RESERVED 也返回“成功”，但原请求可能从未生产成功（详见幂等报告） |
| I6 高水位恢复不能仅依赖消息集合最大 Seq | **不成立（实现依赖 Mongo `max_seq`）** | 缺 Key 时用 Mongo `max_seq`（含未持久化预留）重建是正确的；但若 Mongo 也回退则失效 |

## 5. 实际证据

本轮为只读，未制造故障。以下为历史实测数据（上一轮）：

- `MALLOC_SEQ:si_aim_sdk_a_aim_sdk_b`：删除前/后行为、重建为 `CURR=52/LAST=102`（`aim-work` 记录）。
- Mongo `seq`：`{"conversation_id":"si_aim_sdk_a_aim_sdk_b","max_seq":102}`。
- 消息 `doc_id=si_aim_sdk_a_aim_sdk_b:0`：有效消息最大 seq=52，无重复 seq。
- 本轮试图复核 Redis 配置与容器状态，**Docker CLI 持续无响应（>5 分钟超时）**，未能读取 `appendonly`/`save`；因此 Redis 持久化方式未在本次确认，按默认镜像行为（RDB 快照开启）视为存在回滚风险。此项列入未验证事项。

## 6. 最小修复建议（本轮不实施）

按优先级：

1. **在状态 0 路径增加单调性校验**：使用前对比 `CURR` 与 Mongo `max_seq`（可低频缓存，如每 N 秒/每次新块时校验），若 `CURR < max_seq` 则拒绝分配并告警，按 `max_seq` 重建 Key。位置：`seq_conversation.go:379-381`。
2. **Key 增加世代标识**：`MALLOC_SEQ` 写入 `EPOCH`（源自 Mongo 文档的单调版本号），回滚后的旧 Key `EPOCH` 落后即被识别为失效。
3. **持久化“曾分配最大 Seq”独立于可回滚数据**：增加只增审计（如 Mongo 独立集合或 WORM 日志），每次 `Malloc` 写入；恢复时取 `max(审计, seq 文档, 消息最大)`。
4. **缩小幂等窗口**：把 `SetSeq` 前移到“写缓存前用占位 Seq”或写缓存与 `SetSeq` 合并为一次 Lua/事务，消除 `[缓存成功, SetSeq 失败]` 的二次分配窗口。
5. **监控**：增加“`CURR` < 消息最大 Seq”“`max_seq` 回退”“块切换告警”的指标。

## 7. 未验证事项

- Redis 持久化模式、是否开启 AOF、是否有从库（Docker 不可用）。
- Mongo 是否有副本集/快照策略（同样未实时核对）。
- Redis 值回退的实际复现（按要求不主动制造数据丢失，未执行破坏性注入）。

## 8. 门禁结论

**SEQ_UNSAFE**：存在明确的 Seq 回退/复用路径（Redis 值回退 + 无高水位校验），因此不能放行进入系统级可靠性测试，需先完成最小修复（建议 1 与 4 优先），再重跑本门禁。

> 说明：正常运维（Key 丢失、服务重启、多实例并发、Kafka 重投已持久化消息）下 Seq 行为是安全的；风险集中在“带旧值的 Redis 恢复”和“幂等窗口内崩溃重放”。

## 9. 修订记录（2026-12-11，修复后复核）

- 本节为对第 0/2/4/8 节的更新，上文保留为门禁审查时（HEAD `ae7fae40`）的历史快照。
- 修复提交：`31d047d8`，详见 `AIM_SEQ_IDEMPOTENCY_FIX_REPORT.md`。
- SQ-01 已修：`seq_conversation.go` 新增 `ensureCacheHighWater`，分配前比对 `LAST` 与 Mongo `max_seq`；`LAST<mongoMax` 删除 Key 重建，`LAST>mongoMax` 拒绝分配并告警，`CURR>LAST` 重建。因此 I1/I2 在不含 Mongo 回滚的前提下成立。
- SQ-02 已修：`BatchInsertChat2Cache` 先 `SetSeq` 再写消息缓存，崩溃重放复用原 Seq；I3 的窄窗口关闭。
- 实测：把 `MALLOC_SEQ:si_u_a_u_b` 改回 `CURR 52 / LAST 102`（Mongo `max_seq=244`）后再发消息，服务端输出
  `seq safety: stale seq cache detected, rebuild block from mongo`，缓存重建为 `CURR 246 / LAST 295`，新消息 seq=245/246，未复用 53–102。
- 仍未覆盖：SQ-03（Mongo 快照回退 + `knownMax` 丢失）、SQ-04、SQ-05/06；以及“每条消息多一次 Mongo 点查”的性能取舍。
- **门禁结论更新为 `SEQ_P0_FIXED_PENDING_REVIEW`**：SQ-01/SQ-02 的阻断条件已消除并完成回归，但需验收方复核修复与残余风险后方可放行 G1–G7。
