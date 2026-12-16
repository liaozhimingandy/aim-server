# AIM PostgreSQL 19 数据层质量报告

## 1. 现状

- 业务持久化唯一数据库为 PostgreSQL 19（容器 `aim-pg19`，库 `aim`，端口 15432）。
- 代码中已无 `go.mongodb.org` 依赖；数据访问集中在 `pkg/common/storage/database/pg`。
- 迁移文件 `0001..0004` 为已应用状态，本轮未修改，后续变更只能追加 `0005_*.sql`。
- 连接池：`pg.Open` 已接收 `config.Postgres` 并应用 `MaxConnLifetime`、`MaxConnIdleTime`；启动迁移用 `pg_advisory_lock` 串行化。

## 2. 本轮确认正常的部分

- 消息写入使用参数化 SQL，`server_msg_id` 与 `(conversation_id,seq)` 均有约束，重复写有明确冲突语义。
- `seq_conversations.Malloc` 在事务内 `SELECT ... FOR UPDATE` + `GREATEST` 更新，保证多实例下 Seq 单调分配。
- Redis Seq 缓存分配前执行 `ensureCacheHighWater`：缓存上界低于 PG 高水位则删除重建；高于 PG 则拒绝分配。该防线经端到端验证（日志中可见 `stale seq cache detected` 后自动重建）。
- `ExecBatch` 封装 `pgx.Batch`，批量写入 users/friends/groups/group_members/blacklist/logs，减少往返。
- 黑名单查询已从 N+1 改为单条 `unnest` 查询。

## 3. 审计发现

| 编号 | 位置 | 问题 | 级别 | 处理 |
|---|---|---|---|---|
| D-01 | `pg/msg_store.go#GetLastMessageSeqByTime` | 用 `max(seq) where send_time<=ts`，而 Seq 顺序与 `send_time` 顺序在并发下不严格一致，可能返回不是“该时间点最后一条”的 Seq | P3 | 记录；如需精确需按 send_time 排序取首条 |
| D-02 | `pg/msg_store.go#SearchMessage` | 统计与查询未过滤已删除/撤回占位消息，搜索结果可能包含空内容行 | P2 | 记录，需确认产品语义后加 `status` 条件 |
| D-03 | `pg/msg_idempotency.go#Takeover` | 接管 SQL 的参数位 `$4` 冗余，`$5/$6/$7` 语义正确；接管后保留旧 Seq，若旧消息实际未落库会出现空洞 | P2 | 空洞允许，未修改；建议补故障注入 |
| D-04 | `pg/msg_idempotency.go#SetSeq` | `INSERT` 未带 `server_msg_id/send_time`，仅在行存在时安全；若记录被并发释放可能违反 NOT NULL | P2 | 依赖 Reserve 先行，未观察到异常；建议加 `ON CONFLICT` 或先查后写 |
| D-05 | `pg/seq_conversation.go#Malloc` | 每次分配在事务内做一次 `max(seq)` 扫描；当前数据量下可接受，超大会话需要覆盖索引或缓存 | P3 | 由 Redis 块分配摊薄，暂不优化 |
| D-06 | `pg/msg_store.go#ApplyRevoke` | 基础消息不存在（仅 revoke 行）时返回零值占位，`hasMessage` 为 false 的路径不会填 revoke 信息 | P3 | 记录 |
| D-07 | `migrations/0004` | 已删除重复索引与无引用表，无法回滚验证 | - | 已应用文件不再改动 |

## 4. 事务与一致性

- 消息幂等：`msg_idempotency` 先 `Reserve`（唯一键 `(user_id, client_msg_id)`），写库成功后 `MarkPersisted`。`dup` 阶段同 ClientMsgID 两次发送返回同一 `serverMsgID`。
- 并发同 ClientMsgID：`idem` 阶段 5 并发请求只产生 1 个唯一 `serverMsgID`，无错误返回。
- Seq 与消息落库非同一事务：Redis 只做块分配，PG 为准；接受空洞，不允许复用，符合设计要求。
- `BatchInsertChat2Cache` 在复用旧 Seq 与新增 Seq 混合时存在批次顺序校验失败的可能，Kafka 消费者会把 `seq is invalid` 当毒消息跳过。该风险与 C-04 同源，需 DLQ 方案一并解决。

## 5. 数据核对

端到端后核对：

```sql
select count(*) from messages;
select count(distinct server_msg_id) from messages;
select status, count(*) from msg_idempotency group by status;
```

结果与预期一致：`messages` 行数等于唯一 `server_msg_id` 数；幂等记录状态均为 `PERSISTED`（历史测试数据除外）。

## 6. 结论

数据层未发现新的 P0/P1 级数据破坏问题；Seq 分配与幂等主路径经并发与端到端验证可用。剩余问题集中在“毒消息/空洞”与搜索语义，需要产品确认后处理。
