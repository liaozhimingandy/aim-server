# 测试说明（Server）

## 1. 环境准备

- Go 1.27（`D:\temp\im\tools\go\bin\go.exe` 或 PATH 中的 go）
- 离线模块缓存：`GOMODCACHE`、`GOCACHE` 指向已有缓存目录
- 离线编译必须设置：`GOFLAGS=-mod=mod`、`GOPROXY=off`、`GOSUMDB=off`
- 运行依赖：PostgreSQL 19、Redis、Kafka、RustFS（隔离环境，勿使用生产实例）

## 2. 静态检查与单元测试

```powershell
go build ./...
go vet ./...
go test ./... -count=1
```

说明：

- 本仓库含大量需要外部依赖的集成型测试，部分用例在不具备环境的机器上会 skip 或失败；结果需按用例如实记录，不得用“编译通过”替代测试通过。
- `go mod tidy` 只在独立副本中执行并 diff 审查，禁止直接覆盖 `go.mod`/`go.sum`。

## 3. 服务入口检查

至少验证每个入口可启动并监听：

```powershell
.\bin\aim-rpc-auth.exe -c .\config
```

判定标准：日志出现监听成功、`Get-NetTCPConnection -LocalPort <port>` 可见 LISTENING。

## 4. 端到端验证

推荐复用 `p06-harness`（AIM 隔离环境测试工具，非本仓库代码）覆盖：

| 场景 | stage |
| --- | --- |
| WebSocket 连接与登录 | `ws` |
| 单聊发送 | `send` / `sendone` |
| 群聊 | `group` / `groupnew` |
| 离线消息 | `offline` |
| 多端 | `multi` |
| 未读数 | `unread` |
| 重复提交（ClientMsgID） | `dup` / `idem` |
| Seq 列表 | `seqlist` |
| 断线重连 | `reconnect` |
| 媒体上传下载 | `media`（配合 `objtest`） |
| 数据核对 | `dump` |

证据要求：请求/响应原文、`ServerMsgID`、`ClientMsgID`、`Seq`、PostgreSQL `messages` 行与 `msg_idempotency` 状态、Kafka offset/消费组状态、服务端日志。

## 5. 可靠性专项

- Kafka 多分区确认：暂停/恢复 PostgreSQL，观察 `toPG` offset 是否保留、恢复后是否补齐。
- Seq 防线：清空 Redis `MALLOC_SEQ` 键后确认从 PostgreSQL `seq_conversations` 高水位继续；构造水位记录回退确认拒绝分配。
- 幂等：相同 `clientMsgID` 重复提交 N 次，核对 PostgreSQL `messages` 行数与返回的 `serverMsgID`/`Seq`。

## 6. 报告口径

每项结论必须标注 PASS / FAIL / BLOCKED / NOT_TESTED，并附实际命令与输出摘要。未实际执行的平台或场景一律 NOT_TESTED。

## 7. PostgreSQL 环境变量覆盖测试

```powershell
go test ./pkg/common/config/ -run TestPostgresEnvOverride -v
```

用例会在临时目录生成最小 `postgres.yml`，然后通过 `AIMENV_POSTGRES_*` 覆盖已存在键（host/port）与缺失键（sslMode/maxOpenConns/database），验证优先级与注入能力。
