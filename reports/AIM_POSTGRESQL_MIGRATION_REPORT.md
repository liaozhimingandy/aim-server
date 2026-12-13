# AIM PostgreSQL 19 迁移总报告

状态：**AIM_POSTGRESQL_19_MIGRATION_PARTIAL**

本报告只记录已实际执行并用真实 PostgreSQL 19 实例验证的内容。未完成项在第六节逐条列出，不做任何“已完成”推断。

## 1. 基线

| 项目 | 值 |
|---|---|
| aim-server 分支 | `feature/postgresql-19-migration` |
| 迁移前基线 HEAD | `3fe35c507575669ad80fe8b683ccfc8e48f82587` |
| v0.1.0 标签 | `95eaef809e9372fc38da57d87d9a1fa1a694b6e3`（未移动、未覆盖） |
| 本阶段提交 | `8147bcf094c14a31b9a985d31abc90cfa3a8ea99` |
| aim-core-sdk | `main` / `b55b34ed3943bff9e8c6c14c429cc0a4eef3b8e2`（本次未修改，未产生提交） |

未建立 OpenIM 上游跟踪，未推送远程。

## 2. PostgreSQL 19 环境证据

| 项目 | 值 |
|---|---|
| 完整版本 | `PostgreSQL 19.0 (Debian 19.0-2.pgdg13+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit` |
| `server_version` | `19.0 (Debian 19.0-2.pgdg13+1)` |
| 镜像名 | `postgres:19.0` |
| 镜像 ID / config digest | `sha256:d4bc84774caeb69f85d1453368c340824392d6ca9bca20ba8594b7f47ffa39e2` |
| linux/amd64 manifest digest | `sha256:3fb624f672a1cb628d0bdc0f533cffad31345421eedf16ab1f85ed1ea0d07d2e` |
| 容器 | `aim-pg19`，端口 `15432 -> 5432`，库 `aim`，用户 `aim` |
| 数据卷 | `aim-pg19-pgdata`，挂载点 `/var/lib/postgresql`（PG18+ 单挂载点约定） |
| 健康检查 | `pg_isready -U aim -d aim`，状态 `Up (healthy)` |
| Go 驱动 | `github.com/jackc/pgx/v5 v5.7.5` |
| Roadmap 固定 | 启动自检：`server_version` 不以 `19.` 开头直接拒绝启动 |

镜像获取方式：本机 Docker 直连 registry-1.docker.io 超时，Docker Desktop 内置代理无效；改为通过本机 Clash 代理（`127.0.0.1:7890`）手工调用 registry API 拉取 blob，用 Go 生成 docker-archive 后 `docker load`。脚本产物在 `D:\temp\im\workspace\aim-work\pull-pg19.ps1`、`mkimage.go`、`pg19-import\`（保留可复现）。

## 3. 已交付代码

新增：

- `pkg/common/storage/database/pg/pg.go` — pgx 连接池、版本化 `schema_migrations`、Migration 执行器（checksum 校验，重复执行幂等）。
- `pkg/common/storage/database/pg/migrations/0001_init.sql` — 覆盖全部业务集合的关系模型初始 Schema。
- `pkg/common/storage/database/pg/seq_conversation.go` — Seq 高水位 PostgreSQL 实现。
- `pkg/common/storage/database/pg/msg_idempotency.go` — ClientMsgID 幂等 PostgreSQL 实现。
- `pkg/common/storage/database/pg/messages.go` — 行式 `messages` 表写入/批量读/游标分页/MaxSeq。
- `pkg/common/storage/database/pg/pg_integration_test.go` — 真实 PG19 集成测试（5 用例）。
- `pkg/common/storage/store/stores.go` — PostgreSQL / MongoDB 后端选择器（含 19.x 版本自检）。
- `cmd/aim-pg-migrate/main.go` — MongoDB → PostgreSQL 历史数据迁移工具。

修改：

- `pkg/common/config/config.go` — 新增 `config.Postgres`（Host/Port/Database/Username/Password/SSLMode/连接池/DSN）。
- `pkg/common/cmd/constant.go`、`msg.go`、`msg_transfer.go` — 注册 `postgres.yml`。
- `internal/rpc/msg/server.go`、`internal/msgtransfer/init.go` — Seq/幂等存储按 `postgres.yml` 切换。
- `docker-compose.yml` — 新增 `postgres` 服务（`${POSTGRES_IMAGE:-postgres:19.0}`，健康检查、持久化卷）。
- `go.mod` / `go.sum` — 引入 pgx v5.7.5（go 指令 1.23.0 + toolchain go1.24.6）。

## 4. 已用真实环境验证的能力

1. Schema：19 张表在真实 PG19 创建成功（`schema_migrations` 1 条，`0001_init.sql` 68ms）。
2. Seq：`Malloc` 预分配、`SetMaxSeq` 只增不减、持久化高水位低于已持久化消息时拒绝分配（3 个用例）。
3. 幂等：`Reserve` 首次抢占 / 重复请求返回原 ServerMsgID / 状态机 RESERVED→SEQ_ASSIGNED→PERSISTED / 租约接管 / Release 条件删除。
4. 行式消息表：批量写入、Kafka 重放按 `server_msg_id` 幂等吸收、同会话 `seq` 复用被唯一约束拒绝、游标分页、MaxSeq。
5. 运行时：msg rpc 与 msgtransfer 启动日志输出 `postgres storage enabled … serverVersion 19.0`；harness 幂等场景 3 轮重放与 5 并发去重全部 PASS，记录落在 PG（`status=PERSISTED`）。
6. 故障：PG 停机时发送返回明确错误且服务不崩溃；PG 恢复后同一场景自动重连并 PASS。

## 5. 数据迁移结果（隔离环境 `yourim_p06`）

| Collection | 迁移结果 | 数量 |
|---|---|---|
| `seq` | SUCCESS | mongo 14 → PG `seq_conversations` 14 |
| `msg_idempotency` | SUCCESS | mongo 47 → PG 47（另有 2 条运行时新增） |
| `msg`（消息数组） | SUCCESS（行式） | 扫描 17 文档 / 198 条数组元素，去重后 106 条 → PG `messages` 106 行，`count matches` |
| 其余 14 个 Collection | NOT_MIGRATED | 见第六节 |

迁移工具可重复执行：第二次执行 `inserted=0`、行数一致，说明幂等。MongoDB 原始数据未删除。

注：MongoDB 侧存在 92 条重复 `server_msg_id`（同一消息出现在多个 `doc_id` 文档的 `msgs` 数组中），这是原数组模型的固有冗余，迁移时已按 `server_msg_id` 去重。

## 6. 未完成项（判定 PARTIAL 的原因）

1. **消息运行时仍走 MongoDB**：`msg` 的读写（`CommonMsgDatabase`/`MsgTransferDatabase`）、Kafka `toMongo` 消费者仍写 Mongo 文档模型。行式 `messages` 表目前只由迁移工具与集成测试写入，尚未接入消息发送/拉取链路。
2. **其余 DAO 未迁移**：user、friend、friend_request、black、group、group_member、group_request、conversation、seq_user、s3(object)、log、version_log、subscribe_user 仍为 mgo 实现。
3. **Seq 切换存在混合期风险**：本次在 PG 中启用了 Seq 与幂等，但消息仍在 Mongo；在历史 seq 基线导入前，PG 侧高水位从 0 起算。已发现 harness 在首次切换时对 `si_u_a_u_b` 分配了 seq 1/2，而 Mongo 历史已用到 295 —— 该会话出现 seq 复用（测试数据）。执行 `aim-pg-migrate -mode seq` 后 PG 高水位回到 295。**结论：Seq 与消息存储必须同批切换，或切换前强制导入 seq 基线并校验。**
4. **Kafka 消费确认未改造**：Offset 提交仍与 Mongo 写入绑定，PG 写入失败不会阻止提交（因为消息还不写 PG）。
5. **MongoDB 依赖未移除**：运行时仍需要 Mongo，`docker-compose.yml` 仍保留 `mongodb` 服务，旧数据与卷保留。
6. **业务端到端、故障、性能测试**只覆盖了与 Seq/幂等相关的片段，单聊/群聊/媒体/多端全链路未在纯 PG 环境下验证。
7. **SDK 未验证**：本次不需要改 SDK，但多平台兼容性未回归。

## 7. 下一阶段建议顺序（阻断项优先）

1. 把 `messages` 行式表接入 `msg` 发送/拉取与 `toMongo` 消费者（含事务边界与 Offset 语义），这是唯一业务持久化落地的关键路径。
2. 在同一批提交中把 Seq 与消息写入一起切到 PG，并实现“切换前 seq 基线导入校验”门禁。
3. 迁移 user/friend/group/conversation 等外围 DAO（可按服务逐个切换）。
4. 全部切换后删除 Mongo 服务/驱动，保留旧数据卷待人工批准。
5. 补全端到端、故障、性能测试。

## 8. 验收判定

- PostgreSQL 19 是唯一业务持久化数据库：**否**（消息、用户等仍为 Mongo）。
- Seq 不复用：PG 侧机制已实现并测试，但混合期已出现一次真实复用（测试数据），需按第 7 节第 2 条修复后才可判定。
- ClientMsgID 幂等：PG 实现与运行时验证通过（幂等记录已在 PG）。
- 结论：**AIM_POSTGRESQL_19_MIGRATION_PARTIAL**，停在人工验收点，未推送远程，未删除旧 MongoDB 数据。
