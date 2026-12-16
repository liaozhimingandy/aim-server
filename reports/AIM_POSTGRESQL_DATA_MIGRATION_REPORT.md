# AIM PostgreSQL 历史数据迁移报告

工具：`cmd/aim-pg-migrate`（Go，mongo-driver + pgx v5）
源库：`mongodb://127.0.0.1:37117` / `yourim_p06`
目标库：`postgres://aim:aim123@127.0.0.1:15432/aim`（PostgreSQL 19.0）

## 1. 执行命令

```text
aim-pg-migrate.exe -mongo-uri mongodb://127.0.0.1:37117 -mongo-db yourim_p06 \
  -pg-dsn "postgres://aim:aim123@127.0.0.1:15432/aim?sslmode=disable" -mode all
```

支持 `-mode seq|idempotency|messages|all`、`-dry-run`、`-batch`。

## 2. 实际执行结果

首次 dry-run（不写库，仅统计）：

```text
[SUCCESS] seq: mongo_docs=14 written=14 pg_rows=2 dry_run=true
[SUCCESS] idempotency: mongo_docs=47 written=47 pg_rows=3 dry_run=true
[SUCCESS] messages: mongo_docs=17 mongo_msgs=106 inserted=0 pg_rows=2 dry_run=true
```

正式执行（清理掉集成测试写入的 `si_pg_*` 测试数据后）：

```text
[SUCCESS] seq: mongo_docs=14 written=14 pg_rows=14 dry_run=false
[SUCCESS] idempotency: mongo_docs=47 written=47 pg_rows=49 dry_run=false
[SUCCESS] messages: mongo_docs=17 mongo_msgs=106 inserted=106 pg_rows=106 dry_run=false
[NOT_MIGRATED] messages: 92 duplicate server_msg_id inside mongo skipped
[SUCCESS] messages: row count matches
```

第二次重复执行：

```text
[SUCCESS] seq: mongo_docs=14 written=14 pg_rows=14 dry_run=false
[SUCCESS] idempotency: mongo_docs=47 written=47 pg_rows=49 dry_run=false
[SUCCESS] messages: mongo_docs=17 mongo_msgs=106 inserted=0 pg_rows=106 dry_run=false
[NOT_MIGRATED] messages: 92 duplicate server_msg_id inside mongo skipped
[SUCCESS] messages: row count matches
```

`inserted=0` 且行数不变，说明工具幂等（断点续传安全）。

## 3. 核对结果

| 核对项 | 结果 |
|---|---|
| 消息文档数 | mongo 17 文档 → 扫描完成，无失败文档 |
| 消息条数 | 198 条数组元素（含 92 条重复 `server_msg_id`）→ 去重 106 条 → PG 106 行 |
| 消息 ID | `count(distinct server_msg_id)=106`，与行数一致 |
| 非法 seq | `seq<=0` 行数 0 |
| 会话 Seq | `si_u_a_u_b` PG `max_seq=295`，与 Mongo `seq` 一致；`si_aim_sdk_a_aim_sdk_b=102` |
| 幂等记录 | mongo 47 条全部导入；PG 49 条 = 47 历史 + 2 条运行时新增 |
| 媒体引用 | 消息 `content` 原样迁移（字符串内容不变），未改写 URL/对象键 |
| 用户/群组关系 | 未迁移（DAO 未切换），标记 NOT_MIGRATED |

## 4. 结果分类

| Collection | 分类 | 说明 |
|---|---|---|
| `msg` | SUCCESS | 行式落地，条数与 ID 核对一致；Mongo 侧 92 条重复已跳过并记录 |
| `msg_idempotency` | SUCCESS | 全量导入，唯一键冲突不覆盖已有记录 |
| `seq` | SUCCESS | 高水位按 `greatest()` 合并，只增不减 |
| 其他 14 个 Collection | NOT_MIGRATED | 依赖的 DAO 尚未切换，未做数据搬运 |

无 FAILED、无 INCONSISTENT（消息行数最终 `count matches`）。首次运行时 PG 中残留集成测试行导致 `pg_rows > mongo_msgs` 的 INCONSISTENT 提示，清理测试数据后消除；该次判定已在本次重跑中修正，未通过修改统计口径掩盖。

## 5. 迁移期发现的问题（重要）

1. **Seq 与消息必须同批切换**：首次仅切换 Seq/幂等到 PG 时，PG 中 `si_u_a_u_b` 高水位从 0 起算，harness 发送的新消息被分配 seq 1、2，而 Mongo 历史已使用到 295，造成该测试会话 seq 复用。执行 `-mode seq` 导入后高水位恢复为 295。结论已写入总报告第 6.3 条，需作为切换门禁。
2. **Mongo 文档模型冗余**：同一 `server_msg_id` 出现在多个 `doc_id` 文档中（92 条），行式表天然消除该问题。
3. 工具不删除源数据，便于回滚比对；旧 Mongo 数据与卷保留。

## 6. 未做

- 用户、好友、群、会话、媒体元数据等 Collection 的历史迁移（依赖对应 DAO 切换）。
- 大规模数据（百万级消息）分页与断点续传实测：当前数据量小，`-batch` 逻辑已实现但未压测。标注 NO_BASELINE。
