# AIM 性能报告

## 1. 说明

本轮没有建立可靠的压测基线，因此**不声明任何吞吐/延迟提升**。以下仅记录有代码依据的性能相关变更与已识别的瓶颈。

## 2. 已实施的低风险优化

| 变更 | 位置 | 预期收益 | 证据 |
|---|---|---|---|
| 在线状态时间改原子读写 | `msggateway/user_map.go` | 消除锁竞争下的伪共享写与 race | 单测 PASS；无基准数据 |
| `GetAll` 返回切片副本 | 同上 | 避免调用方与写路径互相影响；副本成本 O(n) | 单测 PASS |
| 通知拉取按 `Num` 与 1000 上限截断 | `rpc/msg/sync_msg.go` | 阻止超大区间造成的内存与 SQL 放大 | 静态审查 |
| `GetMaxSeq` 使用独立切片 | 同上 | 避免 append 扩容带来的额外分配与语义风险 | 编译/测试 PASS |

## 3. 已识别但未优化

1. `pg/seq_conversation.go#Malloc` 每次分配执行一次 `SELECT max(seq)`；高并发下为热点行竞争。Redis 块分配已把频率降低到每 50/100 条一次，暂不作为瓶颈。
2. `SearchMessage` 统计与分页可能各扫一次；大表下需要覆盖索引与 `status` 过滤。
3. `BatchInsertChat2DB` 依赖连续 Seq 分批；混合新旧 Seq 时会失败重试，造成额外 Kafka 往返。
4. SDK `msg_sync.go` 每轮同步对每个会话复制水位快照（`snapshotSyncedMaxSeqs`）仅用于日志，Debug 关闭时无实际开销；若会话数极大，可改为按需打印。
5. 网关 `writeBinaryMsg` 每条消息加锁写；高扇出场景可改为每连接单 writer goroutine + 队列。

## 4. 可观测性

- 消息链路有关键日志：`msg arrived channel`、`BatchInsertChat2Cache end`、`success incr to next topic`、`batch acknowledged`（含 partition/total/marked/blocked）。
- Seq 安全有明确告警：`stale seq cache detected`、`cached seq ceiling is above durable max_seq`。
- 网关在线状态有 `push user state`/channel 满告警。
- 缺少：消息端到端延迟指标、Kafka LAG、PG 连接池使用率、DLQ 数量。

## 5. 建议的下一步测量

1. 固定硬件下用 harness 压 100/500/1000 QPS 单聊，记录 P50/P99 与 PG 连接池等待。
2. 注入 Kafka 消费延迟，观察 SDK 补拉水位与重复率。
3. 对 `SearchMessage` 造 100 万行数据，记录执行计划与索引命中。

在完成上述测量前，本报告不提供“优化前/后”数字。
