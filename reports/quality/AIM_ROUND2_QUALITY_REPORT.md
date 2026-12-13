# AIM Server 第二轮质量治理报告

- 仓库：`D:\temp\im\workspace\aim-server`
- 分支：`quality/code-audit`
- 本轮提交：`8a2c3d8e`
- 时间：2026-12-12
- 关联：SDK 独立化见 `aim-core-sdk/reports/quality/SDK_INDEPENDENCE_REPORT.md`

## 1. 本轮范围

承接上一轮 `PARTIAL` 结论，优先处理三项遗留：Kafka 毒消息无死信队列、网关 `ResetClient/closedErr` 竞态、配置与日志中的明文密钥。SDK 独立化与日志脱敏在 SDK 仓库单独完成。

## 2. 修复 1：Kafka 毒消息进入死信队列（DLQ）

### 问题

`internal/msgtransfer/online_msg_to_pg_handler.go` 对无法反序列化、空消息、以及 `seq is invalid` 的批次只记日志，然后 `MarkMessage` 提交位点。消息被永久丢弃且无留存，事后无法补偿。

### 方案

新增可配置死信 topic，毒消息先写 DLQ 再提交位点：

- 配置项 `toDLQTopic`（`config/kafka.yml`），缺省回退为 `<toPGTopic>.dlq`；部署配置保持 `toPG.dlq`。
- DLQ 生产者懒加载，正常消息路径不增加 Kafka 连接。
- 写入死信时保留原始 value/key，并附带 headers：`dlq-reason`、`origin-topic`、`origin-partition`、`origin-offset`，便于定位与重放。
- DLQ 写入最多重试 3 次（沿用 300ms 基数退避）。
- **语义选择**：DLQ 写入失败时不提交 offset，中止 claim 触发重投。宁可阻塞分区并告警，也不静默丢消息。
- 新增指标 `msg_transfer_poison_total`，统计已成功进入 DLQ 的毒消息。

### 代码变更

| 文件 | 变更 |
| --- | --- |
| `pkg/common/config/config.go` | `Kafka` 增加 `ToDLQTopic` |
| `config/kafka.yml` | 增加 `toDLQTopic: toPG.dlq` |
| `internal/msgtransfer/online_msg_to_pg_handler.go` | DLQ 生产者、`sendToDLQ`、三类毒消息改走 DLQ |
| `pkg/common/prommetrics/transfer.go` | 新增毒消息计数器并注册 |
| `internal/msgtransfer/online_msg_to_pg_handler_test.go` | 新增 topic 解析与毒消息判定测试 |

### 验证

- `go build -p 1 ./...`、`go vet ./...`、`go test ./...` 全部 PASS。
- 新增单测：显式 topic、缺省回退、空 toPG topic 三种解析；`seq is invalid` 判为毒消息、连接类错误不判为毒消息。
- **未做**：真实注入毒消息到 `toPG` 观察 `toPG.dlq` 落盘（需构造非法 seq 块并确认 PG 现有水位），本轮标记 NOT_TESTED，不以单测冒充端到端。

### 运维前提

- 生产需预先创建 `<toPG>.dlq` topic（或允许 broker 自动建 topic），否则 DLQ 写入失败会按上述语义阻塞分区。
- 消费 DLQ 的工具/告警尚未实现，属于后续工作。

## 3. 修复 2：网关关闭原因与 ResetClient 竞态

### 问题

`Client.closedErr` 由 `readMessage` 多个分支写入、由离线日志读取，无同步；`ResetClient` 直接重建写锁 `c.w` 并清空 `closedErr`，连接复用路径存在数据竞争。

### 方案

- `closedErr` 增加 `errMu sync.Mutex`，读写统一走 `setClosedErr` / `ClosedErr()`。
- 离线日志改用 `client.ClosedErr()`。
- `ResetClient` 不再无条件替换 `c.w`，仅在为 nil 时初始化，避免复用期间指针被并发替换。
- 重置时通过 `setClosedErr(nil)` 加锁清理。

| 文件 | 变更 |
| --- | --- |
| `internal/msggateway/client.go` | `errMu`、访问器、`ResetClient` 调整 |
| `internal/msggateway/ws_server.go` | 读取改为 `ClosedErr()` |
| `internal/msggateway/client_closed_err_test.go` | 并发读写测试 |

### 验证

- `go test ./internal/msggateway/...` PASS，新增并发读写用例通过。
- `-race` 仍 BLOCKED：本机 MinGW 为 32 位，无法链接 amd64 race runtime。该结论与上一轮一致，不视为已通过竞态检测。

## 4. 修复 3：配置密钥与日志脱敏（部分完成）

### 现状核实

- 配置加载 `LoadConfig(path, envPrefix, cfg)` 已支持环境变量覆盖，运行时前缀由文件名生成：`share.yml → AIMENV_SHARE`，字段名点号转下划线大写。因此管理员密钥可通过 `AIMENV_SHARE_SECRET` 注入，无需改代码。
- `config/share.yml` 中仍保留 `secret: openIM123` 作为本地默认值；未改为占位符，因为改动会破坏现有端到端与本地联调。
- MinIO/PG/Redis 连接串同样支持对应 `AIMENV_MINIO_*`、`AIMENV_POSTGRES_*`、`AIMENV_REDIS_*` 覆盖。

### 结论

能力已具备，缺的是**部署规范**：生产部署应通过环境变量注入密钥，并禁止将真实密钥写入仓库配置。本轮未强行修改默认配置，避免制造运行回归。

### 日志脱敏

SDK `msgtest` 调试日志此前打印管理员 secret 与 token；已在 SDK 仓库修复（`redactJSON`，提交 `2438b401`）。Server 侧本轮未发现新增同类打印点。

## 5. 未处理项与状态

| 项 | 状态 | 说明 |
| --- | --- | --- |
| Mongo 命名残留 | 未处理 | 46 个文件仍含 `mongo/mgo` 注释或变量名，但无 `go.mongodb.org` 依赖、无实际读写，属 P3 纯改名；机械改名风险大于收益，暂缓 |
| race 检测 | BLOCKED | 32 位 MinGW 无法链接 amd64 race runtime |
| 故障注入/压测 | NOT_TESTED | 本轮仅做功能回归 |
| DLQ 消费与重放工具 | 未实现 | 仅完成生产侧落盘与指标 |
| 配置默认密钥 | 保留 | 通过环境变量覆盖，需部署规范约束 |

## 6. 端到端回归

重建 `aim-msggateway`、`aim-msgtransfer` 并重启后执行 `p06-harness`：

| stage | 结果 |
| --- | --- |
| ws | PASS（admin token、1001 GetNewestSeq） |
| send | PASS（1003 发送、2001 推送解码） |
| offline | PASS（异步落库、1002 离线拉取） |
| multi | PASS（多设备扇出） |
| unread | PASS（1006 maxSeq/hasReadSeq、HTTP 已读） |
| media | PASS（图片消息与 URL 拉取） |
| reconnect | PASS（断线重连后 1001） |
| seqlist | PASS（1005 按 seq 列表拉取） |
| idem | PASS（5 并发同 clientMsgID） |
| dup | OBSERVED（重复发送被接受，存储条数 0，与上轮一致） |

`group/groupnew` 本轮未执行，仍为 NOT_TESTED。

## 7. 结论

本轮完成两项 P1 可靠性修复（DLQ、网关关闭竞态）与一项安全收敛（日志脱敏），并完成 SDK 依赖独立化。两仓库现在互不依赖，也不依赖 OpenIM 上游模块。

仍为 **PARTIAL**：race、故障注入、DLQ 消费重放、Mongo 命名清理未完成；配置密钥依赖部署侧环境变量注入，仓库默认值未改。
