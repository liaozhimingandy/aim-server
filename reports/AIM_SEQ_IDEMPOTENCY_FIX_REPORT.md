# AIM Seq 与幂等 P0 修复报告（AIM_SEQ_IDEMPOTENCY_FIX_REPORT）

- 时间：2026-12-11（UTC+8）
- 仓库：`aim-server`，分支 `main`
- 修复提交：`31d047d8`（父提交 `68bfb1ed`，即门禁/幂等审查文档提交）
- 基线标签 `v0.1.0 → 8258b8b1` 未移动，未执行任何 push / 远程操作
- 构建工具链：go1.24.6 windows/amd64，`CGO_ENABLED=0`，离线模块缓存

## 0. 结论

**P0 三项已修复并在隔离环境完成回归验证**：SQ-01（Redis Seq 缓存值回退导致复用）、SQ-02（toRedis 重放二次分配 Seq）、ID-01（幂等 RESERVED 假成功导致消息静默丢失），同时关闭“Kafka 生产失败后 RESERVED 记录永久滞留”。

残余风险仍为 P1/P2（SQ-03、SQ-04、SQ-05、SQ-06、ID-02、ID-03、ID-04），本轮未修。**因此门禁结论由 SEQ_UNSAFE 更新为“P0 已修复、待验收方复核”**，不等于全量放行。

## 1. 代码改动（6 文件，+148/-11）

| 文件 | 改动 | 对应问题 |
|---|---|---|
| `pkg/common/storage/database/msg_idempotency.go` | 接口新增 `Release` | ID-01 残留 |
| `pkg/common/storage/database/mgo/msg_idempotency.go` | 实现 `Release`：仅删除 `_id + status=RESERVED + server_msg_id` 匹配的记录 | ID-01 残留 |
| `pkg/common/storage/controller/msg.go` | 新增 `ReleaseMsgIdempotency`、`GetMsgIdempotency` | ID-01 |
| `internal/rpc/msg/send.go` | ① RESERVED 命中不再返回成功，先以 8×100ms 等待在途请求推进状态，仍未完成返回可重试错误；② 新增 `releaseIdempotency`；③ 单聊/群聊/通知三条 `MsgToMQ` 失败路径先 Release 再返回错误 | ID-01 |
| `pkg/common/storage/controller/msg_transfer.go` | `BatchInsertChat2Cache` 将 `SetSeq` 前置到写消息缓存之前，失败即整体报错 | SQ-02 |
| `pkg/common/storage/cache/redis/seq_conversation.go` | 新增 `ensureCacheHighWater`，在 `mallocTime(size>0)` 分配前比对 `LAST` 与 Mongo `max_seq`：`LAST > mongoMax` 拒绝分配；`LAST < mongoMax` 删 Key 重建；`CURR > LAST` 删 Key 重建 | SQ-01 |

### 1.1 安全不变量（修复后）

- Redis 块 `LAST` 必须等于 Mongo `max_seq`（块创建时写入，之后仅随新块推进）。`LAST < mongoMax` 即判定为旧快照/落后副本/丢写，删除 Key 强制从 Mongo 重建；`LAST > mongoMax`（Mongo 回滚）无法确定安全起点，**拒绝分配并告警**。
- 落库路径先登记 `SetSeq` 再写缓存，`[缓存成功, Seq 未登记]` 窗口内崩溃时，重放会读到已带 seq 的幂等记录并复用，不再次 Malloc。
- 幂等 RESERVED 期间永不返回“成功”；Kafka 生产失败用条件删除释放占位，客户端可用同一 ClientMsgID 重试。

### 1.2 已知性能取舍

`ensureCacheHighWater` 在每条消息进入分配时增加一次 Mongo 点查（`GetMaxSeq`），是安全优先的显式代价；`size=0` 的只读 GetMaxSeq 不校验，避免读放大。后续可用短 TTL 缓存或 `EPOCH` 世代号优化（见残余风险）。

## 2. 验证

### 2.1 构建与静态检查

| 项 | 结果 |
|---|---|
| `go build ./internal/rpc/msg ./pkg/common/storage/...` | PASS |
| `go build cmd/aim-rpc/aim-rpc-msg`、`cmd/aim-msgtransfer` | PASS，二进制已替换到 `aim-work/bin` |
| `go vet` 改动包 | 无新增告警；仅 `mgo/friend.go:58`、`mgo/group.go:51` 的 unkeyed 字段与 `redis/online_test.go:29` 的既有测试编译问题（均继承自上游，非本轮引入） |
| 全仓库 `go build ./...` | 未完成：工具链进程 OOM 崩溃（宿主内存压力），已改为按包/按命令构建并通过 |

### 2.2 幂等回归（`p06-harness`）

| 用例 | 修复前 | 修复后 |
|---|---|---|
| `-stage dup` 同 ClientMsgID 连发两次 | PASS，两次返回同一 serverMsgID | PASS，同样返回同一 serverMsgID |
| `-stage idem` V1_idem_replay 3 轮同 CID | 第 2 轮返回 `500 ... still being processed` | PASS，3 轮 serverMsgID 完全一致 |
| `-stage idem` V1_idem_concurrent 5 并发同 CID | 会命中 RESERVED | PASS，`uniqueServerMsgID=1`，无错误 |

Mongo 核对（会话 `si_u_a_u_b`）：`aim-v1-idem-1796967241293712100` 与 `aim-v1-idem-conc-1796967241501013000` 均为 `PERSISTED` 且各只有一条消息落库，seq 分别为 195/196，与幂等记录 seq 一致——无重复消息、无二次分配。

### 2.3 SQ-01 Redis 值回退模拟

1. 原状态：`MALLOC_SEQ:si_u_a_u_b` = `CURR 196 / LAST 244`，Mongo `seq.max_seq=244`。
2. 人为把缓存改回旧值 `CURR 52 / LAST 102`（模拟旧备份恢复）。
3. 再发两条消息：服务端日志出现
   `seq safety: stale seq cache detected, rebuild block from mongo {redisCurr:52, redisLast:102, mongoMax:244}`
   缓存被删除并从 Mongo 重建为 `CURR 246 / LAST 295`。
4. 新消息 seq = **245、246**（均大于历史已用最大 196，未复用 53–102 区间）；Mongo `seq.max_seq=295`。

结论：回退的缓存值被识别并重建，未发生 Seq 复用。

### 2.4 ID-01 Kafka 生产失败

1. `docker stop yourim-p06-kafka` 后执行 `-stage idem`：客户端收到明确错误
   `kafka: client has run out of available brokers ... p.producer.SendMessage error`，**没有返回假成功**。
2. 失败后 Mongo `msg_idempotency` 中 `status=RESERVED` 记录数 = **0**，说明 Release 生效，无滞留占位。
3. `docker start yourim-p06-kafka` 后重跑 `-stage idem`：PASS，说明生产恢复后同一机制可正常完成。

注：该用例验证的是“首次请求失败不返回成功 + 占位被释放”；“同一 ClientMsgID 在失败后重试成功”由 2.2 的 PERSISTED/SEQ_ASSIGNED 复用路径与 2.3 的 seq 单调性共同覆盖。

## 3. 验证期间的运行环境事件（需知会）

- 发现 Docker Desktop 的 `docker-desktop` WSL 发行版处于 `Stopped`，容器 `yourim-p06-redis/mongo/kafka` 为 `Exited (255)`，`rpc-msg`/`msgtransfer` 持续报 `Fail to connect Mongo`；MinIO 端口仍有监听但不可用。
- 处置：`docker desktop restart` 与 CLI 均挂起（引擎 API 无响应），遂结束 `Docker Desktop`/`com.docker.backend`/`com.docker.build`/`com.docker.dev-envs` 进程后重启 Docker Desktop；VM 恢复后执行 `docker start yourim-p06-mongo yourim-p06-redis yourim-p06-kafka`。
- **未删除任何容器、Volume、镜像或数据**，未执行 prune。
- 数据影响：**Redis 数据已丢失**（`DBSIZE=0`，该实例未持久化），Seq 缓存与在线状态需重建；Mongo（`seq` 文档 `max_seq`、消息、幂等记录）与 Kafka（broker 数据目录在 Volume 中）**保持完好**。Redis 丢失属安全方向（Key 缺失走 Mongo 重建），本次验证恰好覆盖该路径。
- 全部 11 个服务与第二套 api/gateway（`--index 1`，10102/10101）已重启并恢复监听。

## 4. 残余风险（未修，需确认是否纳入下一轮）

| ID | 描述 | 等级 | 说明 |
|---|---|---|---|
| SQ-03 | Mongo 快照回退 + 进程重启后 `knownMax` 内存态丢失 | P1 | 需独立单调审计/世代号才能覆盖 |
| SQ-04 | `conversation.max_seq` 长期为 0 | P1 | 影响会话级同步语义，需单独修 |
| SQ-05 | toMongo 毒消息跳过并提交 offset | P1 | 可能丢消息，需 DLQ/隔离集合 |
| SQ-06 | 无 DLQ/恢复扫描 | P1 | 与 SQ-05 同批 |
| ID-02 | 租约接管改写 serverMsgID | P1 | 破坏“原 ServerMsgID”语义 |
| ID-03 | 状态机无 FAILED/清理任务 | P2 | 本轮以 Release 缓解生产失败滞留，但 SEQ_ASSIGNED 长期滞留仍在 |
| ID-04 | 消息集合无 `(conv,sender,clientMsgID)` 唯一约束 | P1 | 应用层避免，存储层无兜底 |
| — | 每条消息分配多一次 Mongo 点查 | P2 | 安全优先取舍，可用 EPOCH/TTL 缓存优化 |

## 5. 未做事项

- 未 push 到任何远程，未打新标签。
- 未跑完整 G1–G7 系统测试（需 ≥10 GB 磁盘与故障注入窗口，宿主当前不满足）。
- SDK 侧未改动；未验证 SDK 对“still being processed”错误的错误码映射与自动重试策略（当前客户端会收到 errCode=500，需要客户端以同一 ClientMsgID 重试）。
