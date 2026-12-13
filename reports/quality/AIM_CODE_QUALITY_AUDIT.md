# AIM V1 全项目代码质量审计报告

- 审计时间：2026-12-12
- Server 仓库：`D:\temp\im\workspace\aim-server`，分支 `quality/code-audit`，基线 `3cb84566`
- SDK 仓库：`D:\temp\im\workspace\aim-core-sdk`，分支 `quality/code-audit`，基线 `b55b34ed`
- 本轮修复提交：Server `3beb0eb4`，SDK `216100d0`
- 结论：**PARTIAL**（详见最终报告）

## 1. 基线状态

| 项目 | Server | SDK |
|---|---|---|
| Go 版本 | go1.24.x（`GOTOOLCHAIN=local`） | 同左 |
| 全量编译 `go build ./...` | PASS | PASS |
| 静态检查 `go vet ./...` | PASS | PASS（修复前 2 条失败） |
| 单元测试 `go test ./...` | PASS | PASS（按构建标签分层） |
| `go test -race` | BLOCKED | BLOCKED |
| CGO / sqlite 测试 | 不依赖 | BLOCKED（`CGO_ENABLED=0`，本机 MinGW 为 32 位） |

基线中原有的失败与处理：

- SDK `go vet`：`internal/interaction/msg_sync.go` 打印含 `sync.Mutex` 的 protobuf 结构体；`msgtest/module/msg_sender.go` 未导出字段带 json tag。均已修复。
- SDK `tools/yamlfmt`（Server）测试断言与 `yaml.v3` 实际返回的 `DocumentNode` 不一致，且把合法的 `key:` 当作非法 YAML；已改为语义断言。
- SDK `pkg/db` 的 sqlite 测试依赖 CGO，本机无法运行，已按标准做法加 `//go:build cgo`，属环境限制，不记为通过。

## 2. 架构与职责

- Server 分层清晰：`internal/api`（HTTP）→ `internal/msggateway`（WS）→ `internal/rpc/*`（业务）→ `pkg/common/storage`（cache/PG）→ `internal/msgtransfer`（Kafka → PG → push）。
- 消息主链路：客户端 → SDK → Gateway → rpc-msg → Kafka(toMongo) → msgtransfer → Redis Seq / PG messages → Kafka(toPush) → push → Gateway。
- 数据层已完成 PostgreSQL 单栈，代码中已无 `go.mongodb.org` 依赖，`MALLOC_SEQ` 等缓存以 PG 高水位做一致性校验。
- 主要架构问题：**SDK 仍以 `github.com/openimsdk/openim-sdk-core/v3` 为模块路径，并直接依赖 `github.com/openimsdk/protocol`、`github.com/openimsdk/tools`**，与 Server 的 `aim-im` 本地化策略不一致。该改动会影响全部 import 与 go.mod，属需要人工决策的架构级变更，本轮未实施。

## 3. 本轮确认并修复的问题

| 编号 | 仓库 | 位置 | 级别 | 问题 | 状态 |
|---|---|---|---|---|---|
| B-01 | SDK | `internal/interaction/msg_sync.go` | P1 | 同步水位 map 无锁并发读写，push 与定时同步并发访问 | 已修复 |
| B-02 | SDK | `internal/interaction/msg_sync.go` | P1 | 拉取被服务端限量截断时，水位直接推进到请求区间末尾，中间消息永久跳过 | 已修复 |
| B-03 | SDK | `internal/interaction/msg_sync.go` | P1 | 通知会话水位不推进（修复过程中发现并补齐） | 已修复 |
| B-04 | SDK | `internal/interaction/msg_sync.go` | P2 | `syncMsgBySeqs` 死代码：请求从未填 `SeqRanges`、失败分支不自增 `i` 会死循环、错误被吞 | 已删除 |
| B-05 | SDK | `internal/interaction/msg_sync.go` | P2 | 拉取结果 map 值为 nil 时可能空指针 | 已修复 |
| B-06 | Server | `internal/msggateway/user_map.go` | P1 | `GetAllUserStatus` 在 RLock 下写 `Time`，与 push 并发写形成数据竞争 | 已修复（atomic.Int64） |
| B-07 | Server | `internal/msggateway/user_map.go` | P1 | `GetAll` 返回内部 slice，后续 Set/Delete 原地修改会影响调用方 | 已修复（返回副本） |
| B-08 | Server | `internal/rpc/msg/sync_msg.go` | P1 | 群信息缓存缺失时 `groupInfo.FaceURL` 空指针，搜索接口可被触发 panic | 已修复 |
| B-09 | Server | `internal/rpc/msg/sync_msg.go` | P2 | 通知会话按 Seq 展开无上限，超大区间可造成内存/查询放大 | 已修复（Num + 1000 上限） |
| B-10 | Server | `internal/rpc/msg/sync_msg.go` | P3 | `GetMaxSeq` 在 range 中向同一切片 append，语义脆弱 | 已修复（独立切片） |

## 4. 审计发现但本轮未修改（已记录）

1. **Kafka 毒消息跳过**：`internal/msgtransfer/online_msg_to_pg_handler.go` 对 `seq is invalid` 的消息记日志后 `MarkMessage` 跳过，没有 DLQ 落盘。属既定设计，但存在永久丢消息风险（P1，需产品/架构确认 DLQ 方案）。
2. **`Client.ResetClient` 重置写锁**：连接复用路径会在并发写时替换 `c.w`，仍存在潜在竞态（P2，需要重构连接复用模型）。
3. **`closedErr` 跨 goroutine 无同步**（P3）。
4. **Mongo 命名残留**：46 个 Go 文件仍含 `mongo/mgo` 注释或变量名，但已无驱动依赖、无实际读写（P3）。
5. **配置中明文密钥**：`config/*.yml` 含 `openIM123`、MinIO 密钥样例，部署前必须外部化（P1，运维项）。
6. 消息幂等记录 `RESERVED` 租约恢复依赖时间阈值，进程长时间挂起后由新请求接管；接管后旧 Seq 复用路径未做端到端故障注入验证（P2）。

## 5. 测试与回归摘要

- Server `go test ./...`：全部包 PASS（含 `internal/msggateway`、`pkg/common/storage/database/pg`、`pkg/common/storage/cache/redis`、`tools/yamlfmt`）。
- SDK `go test ./...`：PASS；`go test -tags integration ./msgtest/`：PASS。
- 端到端 harness 11 个阶段：ws/send/offline/multi/unread/media/reconnect/seqlist 全部 PASS；idem 的 replay 与并发去重 PASS；dup 的“同 ClientMsgID 存储条数”为 OBSERVED（按设计由幂等层拦截，不再重复入库）。

## 6. 结论

核心链路的质量问题已完成一轮实际修复并通过回归，但仍存在需要人工决策的架构项（SDK 依赖独立化）与可靠性项（Kafka DLQ）。因此本轮不判定 COMPLETE，判定 **PARTIAL**。
