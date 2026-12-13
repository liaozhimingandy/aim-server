# AIM V1 并发与资源安全审计报告

## 1. 本轮修复

### 1.1 网关用户平台状态

文件：`aim-server/internal/msggateway/user_map.go`

- 问题 1：`UserPlatform.Time` 为 `time.Time`，在 `GetAllUserStatus` 的 `RLock` 分支中被写；`push`（由 `RecvSubChange` 在 `RLock` 下调用）也写。读锁下写共享字段，属明确 data race。
  - 修复：改为 `atomic.Int64`，`push` 用 `Store(UnixNano)`，读取用 `Load()`。
- 问题 2：`GetAll` 返回内部 `[]*Client`；后续 `Set` 会 append，`DeleteClients` 会 `[:0]` 原地复用。调用方在锁外遍历会与写并发。
  - 修复：返回副本。
- 测试：`TestUserMapGetAllReturnsCopy`、`TestUserMapConcurrentStatus`。

### 1.2 SDK 同步水位

文件：`aim-core-sdk/internal/interaction/msg_sync.go`

- `syncedMaxSeqs` 原为无锁 map，且结构体中的 `syncedMaxSeqsLock` 从未使用。
- 修复：所有访问收敛到三个方法，读用 `RLock`，写用 `Lock`；并保证写单调递增。
- 测试：8 写 8 读并发用例；`go test ./internal/interaction/` PASS。

## 2. 未修复但已确认的并发/资源风险

| 编号 | 位置 | 风险 | 级别 | 建议 |
|---|---|---|---|---|
| C-01 | `msggateway/client.go` `ResetClient` | 重置 `c.w` 时，其他 goroutine 可能持有旧 mutex 正在写 conn，导致两个 writer 并发写同一连接 | P2 | 连接对象不复用写锁；改为每连接固定 writer goroutine |
| C-02 | `msggateway/client.go` `closedErr` | 读 goroutine 写、push goroutine 读，无同步 | P3 | 改为 atomic.Value 或 channel close 语义 |
| C-03 | `msgtransfer/online_history_msg_handler.go` | Kafka 消费确认在批次处理完成后逐条 Mark，崩溃时可能重复消费 | P2 | 已有幂等层兜底；建议补故障注入验证 |
| C-04 | `msgtransfer` 毒消息 | 无法反序列化/Seq 非法的消息被跳过并提交位点，无 DLQ | P1 | 增加 DLQ topic 或 `msg_dlq` 表，保留原始负载 |
| C-05 | `pkg/localcache` | 定时刷新 goroutine 依赖 Tick，关闭路径未见统一 wait | P3 | 补 close 与 WaitGroup |
| C-06 | `pkg/tools/batcher` | 队列满时行为需确认是阻塞还是丢弃 | P2 | 明确背压策略并加指标 |

## 3. 资源关闭检查

- HTTP 响应体：SDK `msgtest` 与 Server 内部 HTTP 调用均使用 `defer resp.Body.Close()`，未发现泄漏。
- PG：连接池参数已应用 `MaxConnLifetime/MaxConnIdleTime`，`pgx.Batch` 使用 `SendBatch` 并关闭。
- Kafka：consumer/producer 在 `init.go` 统一创建，进程退出由框架管理；未见重复创建。
- 定时器：`seq_conversation.go#wait` 使用 `NewTimer` 并 `defer Stop()`，无泄漏。
- MinIO：客户端为长生命周期对象，无每次请求新建。

## 4. 竞态检测说明

`go test -race` 在本机 **BLOCKED**：`CGO_ENABLED=0` 时 race 不可用；启用 CGO 后本机 MinGW 为 32 位，amd64 race runtime 无法链接。未把该项标记为通过。

替代验证：

- 对修复点编写并发用例（正常构建下可执行，`-race` 环境具备时可直接复用）。
- 端到端并发场景：`multi`（多端扇出）、`idem`（5 并发同 ClientMsgID）、`reconnect` 均 PASS。

## 5. 结论

已消除两类确定的并发缺陷（在线状态、SDK 水位）。剩余 C-01/C-04 属于需要设计决策的项，未擅自重构。
