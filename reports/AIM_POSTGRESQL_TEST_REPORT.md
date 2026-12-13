# AIM PostgreSQL 测试报告

测试对象提交：`8147bcf094c14a31b9a985d31abc90cfa3a8ea99`（分支 `feature/postgresql-19-migration`）
数据库：真实 `postgres:19.0`，`server_version = 19.0 (Debian 19.0-2.pgdg13+1)`

## 1. 构建与静态检查

| 项目 | 命令 | 结果 |
|---|---|---|
| 全部服务入口编译 | `go build -p 2 ./cmd/...`（CGO_ENABLED=0） | PASS（exit 0） |
| 存储层包编译 | `go build ./pkg/common/...` | PASS |
| 静态检查 | `go vet ./pkg/common/storage/database/pg/ ./pkg/common/storage/store/ ./cmd/aim-pg-migrate/` | PASS（无输出） |
| 服务二进制 | aim-rpc-msg.exe / aim-msgtransfer.exe / aim-pg-migrate.exe 重新编译 | PASS |
| Compose 语法 | `docker compose -f docker-compose.yml config --quiet` | PASS |

已知既有问题未隐藏：全仓库 `go build ./...` 仍受本机内存限制，需 `-p 1/2 + GOMEMLIMIT`；`go vet` 历史告警（`mgo/friend.go:58`、`mgo/group.go:51` unkeyed 字段、`redis/online_test.go:29` unknown field）仍然存在，未在本次修改中处理。

## 2. 真实 PG19 集成测试

命令：

```text
AIM_PG_DSN=postgres://aim:aim123@127.0.0.1:15432/aim?sslmode=disable \
go test ./pkg/common/storage/database/pg -v -count=1
```

结果：

```text
--- PASS: TestMigrateIdempotent (0.04s)
--- PASS: TestSeqConversationMallocAndMonotonic (0.08s)
--- PASS: TestSeqRefusesWhenBelowPersisted (0.06s)
--- PASS: TestIdempotencyReserve (0.06s)
--- PASS: TestMessageStoreRowModel (0.06s)
PASS
ok  github.com/openimsdk/open-im-server/v3/pkg/common/storage/database/pg  0.441s
```

覆盖点：Migration 重复执行、Seq 预分配与单调性、Seq 高水位低于持久化时拒绝分配、幂等状态机与租约、行式消息写入/重放幂等/seq 复用拒绝/批量按 seq 读/游标分页/MaxSeq。

测试中发现并修复的真实缺陷：`BatchInsert` 最初使用无目标 `on conflict do nothing`，导致同会话 seq 复用被静默吞掉；改为 `on conflict (server_msg_id) do nothing` 后，seq 冲突会正常报错（该用例由 FAIL 转 PASS）。

## 3. 运行时端到端（AIM 服务 + harness）

环境：msg rpc / msgtransfer 已切换到 PG（日志 `postgres storage enabled, serverVersion 19.0`）。

| 场景 | 结果 | 证据 |
|---|---|---|
| 幂等重放（3 轮同 clientMsgID） | PASS | 同一 serverMsgID 三次返回 |
| 幂等并发（5 并发同 clientMsgID） | PASS | 唯一 serverMsgID 计数 = 1 |
| 重复消息发送（dup） | PASS | 两次发送返回同一 serverMsgID |
| 离线补拉（offline） | PASS | `preSeq=2 postSeq=296`，1002 区间拉取恢复消息 |
| 幂等记录落库位置 | PASS | PG `msg_idempotency` 2 条 `PERSISTED` 记录 |

说明：以上场景的消息正文仍持久化在 MongoDB，因此只证明 Seq/幂等切换未破坏现有链路，不代表消息已落 PG。

## 4. 故障测试

| 故障 | 操作 | 结果 |
|---|---|---|
| PostgreSQL 停机 | `docker stop aim-pg19` 后发送消息 | 发送返回 `errCode=500 ... dial tcp 127.0.0.1:15432: connectex: actively refused`，服务进程存活（pid 35576 未退出），无 panic |
| PostgreSQL 恢复 | `docker start aim-pg19` 后重跑 | 连接池自动重连，幂等重放与并发用例 PASS |
| PG 版本不符 | 启动自检逻辑（`server_version` 非 `19.` 拒绝启动） | 代码路径存在；未构造非 19 实例（环境只有 19.0） |

未执行：Kafka 暂停/重放、Redis Seq 丢失、连接池耗尽、批量部分失败、多分区失败。原因：消息持久化尚未接入 PG，这些故障点在当前链路上不产生 PG 语义，测了也不构成验收证据。列为待办。

## 5. 未通过的验收项

- 单聊/群聊/媒体/多端的“纯 PG”端到端：未执行（消息仍 Mongo）。
- Kafka Offset 与 PG 写入一致性：未执行（未改造）。
- 性能对比：无可靠旧基线，标记 NO_BASELINE（见性能报告）。
- SDK 多平台：本次未改 SDK，未回归。

## 6. 结论

已通过的测试足以证明：PG19 环境真实可用、Schema 可迁移、Seq 与幂等 DAO 在并发与故障下行为正确。不足以证明“PG 已成为唯一业务持久化数据库”。
