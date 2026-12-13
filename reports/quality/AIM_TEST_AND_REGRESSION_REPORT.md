# AIM 测试与回归报告

## 1. 环境

- Windows 11，PowerShell 7.6.4，Bash 不可用。
- Go：`D:\temp\im\tools\go\bin\go.exe`，`GOTOOLCHAIN=local`，`GOPROXY=off`，`GOMODCACHE=D:\temp\im\tools\gomodcache`，`CGO_ENABLED=0`。
- Server 构建必须 `-p 1`：`msggateway` 链接期会触发 `VirtualAlloc errno=1455`。
- 运行依赖：PG19 `aim-pg19`（healthy）、Redis `yourim-p06-redis`、Kafka `yourim-p06-kafka`、MinIO `yourim-p06-minio`，均为 Docker 容器。
- 服务：12 个 `aim-*.exe` + api/gateway 的 instance 1，共 13 个进程，端口 10002/10102、10001/10101 等。

## 2. 构建与静态检查

| 命令 | Server | SDK |
|---|---|---|
| `go build -p 1 ./...` | PASS | PASS |
| `go vet ./...` | PASS | PASS |

SDK 修复前的 vet 失败：

```text
internal/interaction/msg_sync.go:627:69: call of log.ZError copies lock value: .../sdkws.PullMessageBySeqsReq contains ... sync.Mutex
msgtest/module/msg_sender.go:63:2: struct field sendTime has json tag but is not exported
```

修复后两条均消失。

## 3. 单元测试

```powershell
# Server
go test -count=1 ./...

# SDK
go test -count=1 ./...
go test -count=1 -tags integration ./msgtest/
```

结果：

- Server：全部包 PASS（`internal/msggateway`、`pkg/common/storage/database/pg`、`pkg/common/storage/cache/redis`、`pkg/localcache`、`tools/yamlfmt` 等）。
- SDK：全部包 PASS；`msgtest` 在 `-tags integration` 下 PASS（此前因管理员 userID 默认 `openIMAdmin` 与 AIM 的 `imAdmin` 不一致而失败，已改为环境变量可覆盖并默认 `imAdmin`）。

新增测试：

| 测试 | 覆盖 |
|---|---|
| `TestAdvanceSyncedSeqByPullFullRange` | 完整返回推进到区间末尾 |
| `TestAdvanceSyncedSeqByPullTruncated` | 截断返回只推进到实际最后一条 |
| `TestAdvanceSyncedSeqByPullEmpty` | 无消息不推进、nil 不 panic |
| `TestAdvanceSyncedSeqByPullNotification` | 通知消息水位推进 |
| `TestSetSyncedMaxSeqMonotonic` | 水位不回退 |
| `TestSyncedMaxSeqConcurrentAccess` | 8 写 8 读并发 |
| `TestUserMapGetAllReturnsCopy` | 快照不被后续写污染 |
| `TestUserMapConcurrentStatus` | 在线状态并发读写 |

## 4. 竞态检测

```powershell
$env:CGO_ENABLED=1; go test -race ./internal/interaction/
```

结果：**BLOCKED**。本机 MinGW 为 32 位，race 运行时要求 amd64 cgo；`CGO_ENABLED=0` 时 Go 直接禁用 `-race`。未将该项标记为通过。

## 5. CGO / sqlite 测试

`pkg/db` 下 6 个测试依赖 `gorm.io/driver/sqlite`（mattn/go-sqlite3）。在 `CGO_ENABLED=0` 下无法构建，已加 `//go:build cgo`。当前环境 **BLOCKED**，未执行。

## 6. 端到端回归

工具：`D:\temp\im\workspace\p06-harness\harness.exe`，API 10102 / WS 10101。

| Stage | 关键断言 | 结果 |
|---|---|---|
| ws | admin token、1001 GetNewestSeq（gob+protobuf） | PASS |
| send | 1003 发送、2001 推送、Seq/ClientMsgID 一致 | PASS（seq=359） |
| offline | 异步落库 Seq 前进、重连后 1002 补拉 | PASS（pre=359 post=360） |
| multi | u_a 双端 + u_b 扇出 | PASS |
| unread | 1006 maxSeq/hasReadSeq、HTTP 已读 | PASS |
| dup | 同 ClientMsgID 两次发送 | serverMsgID 相同；存储条数 OBSERVED（幂等层拦截） |
| idem | 3 轮重放 + 5 并发同 ClientMsgID | PASS（唯一 ID=1） |
| media | 图片/文件上传、接收方拉取、URL 200 | PASS（seq=363/364） |
| reconnect | 断线重连后会话恢复 | PASS |
| seqlist | 1005 显式 Seq 拉取 | PASS |
| group/groupnew | 建群/群消息 | NOT_TESTED（本轮未重复，避免已存在群冲突；上一轮已 PASS） |

文本输出中的失败与处理：

- `offline` 首次运行出现 `[FAIL] S4_offline_seq_advance :: seq not advanced pre=256 post=0`。根因是审计过程中对 Redis Seq 块边界做了错误“修正”，导致缓存 `LAST` 与 PG 高水位差 1，`ensureCacheHighWater` 反复删键，同时 `size=0` 快捷路径遗留 LOCK 使 GetMaxSeq 超时。完整回滚后复跑 PASS。该失败为**本次修改引入**，已修复并记录。

## 7. 数据一致性核对

```sql
select count(*) from messages;
select count(distinct server_msg_id) from messages;
select status, count(*) from msg_idempotency group by status;
```

- `messages` 行数 = 唯一 `server_msg_id` 数。
- `msg_idempotency` 历史与新增记录均为 `PERSISTED`，无长期 `RESERVED`。

## 8. 未执行项

| 项 | 原因 | 状态 |
|---|---|---|
| `go test -race` 全量 | 32 位 MinGW，无法链接 race runtime | BLOCKED |
| sqlite DAO 测试 | 需要 CGO | BLOCKED |
| 故障注入（Kafka 重放、PG 断连、Redis 主从切换） | 未搭建故障注入环境 | NOT_TESTED |
| 真机多平台 SDK（Android/iOS/WASM） | 无设备/工具链 | NOT_TESTED |
| 压测 | 无基线环境 | NOT_TESTED |
| group 阶段复跑 | 已有群 ID 冲突，未清理数据 | NOT_TESTED |

## 9. 结论

所有可执行的单测、静态检查与端到端主流程均通过；阻塞项均已如实标注，未通过降低断言或跳过测试制造全绿。
