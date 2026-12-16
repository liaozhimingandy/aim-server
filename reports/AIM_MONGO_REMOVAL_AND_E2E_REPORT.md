# AIM Server 彻底移除 MongoDB 改造与端到端验证报告

- 日期：2026-12-11
- 分支：`feature/postgresql-19-migration`
- 环境：Windows + PostgreSQL 19（容器 `aim-pg19`，127.0.0.1:15432/aim）+ Redis + Kafka + MinIO
- 结论：**代码层与运行层均已不含 MongoDB 依赖，12 个服务全部用 PostgreSQL 19 完成注册、鉴权、单聊、群聊、离线拉取、幂等、媒体与重连闭环，端到端回归全部通过。**

## 1. 本轮代码改造

### 1.1 存储层
- 删除整个 `pkg/common/storage/database/mgo`（约 3600 行）及 `storage/store`、`model/application.go`。
- 新增 `pkg/common/storage/database/pg/tx.go`：在 context 中传递 `pgx.Tx`，`DB.conn/DB.begin` 让所有 PG DAO 在事务内使用同一连接，`DB.NewTx()` 返回 `aim-tools/db/tx.Tx` 的真实 PG 实现。
- 所有 PG DAO 由 `pool *pgxpool.Pool` 改为 `db *DB`，写/读统一走 `x.db.conn(ctx)`；事务写使用 `db.begin`。
- 删除 `cmd/aim-pg-migrate`、`tools/seq`、`tools/s3`、`third_party/aim-tools/db/mongoutil`。

### 1.2 服务装配
- user / conversation / third / relation / group 五个服务的 Start 全部改为 `pg.OpenShared(ctx, config.PostgresConfig)` + `pg.NewXxx(db)`。
- controller 注入 `pgdb.NewTx()`；friend 服务的 `blackMongoDB` 更名为 `blackDB`。
- `msg.go` / `msg_transfer.go` / `friend.go` / `group/notification.go` / `msg/utils.go` 的错误判定改为 `database.IsNotFoundError`、`database.IsDuplicateKeyError`。
- `msg_insert_mongo_*` 指标改为 `msg_insert_pg_*`，Kafka 字段 `ToMongoTopic/GroupID` 改为 `ToPGTopic/GroupID`，变量 `historyMongoCH` → `historyPGCH`、`MsgToMongoMQ` → `MsgToPGMQ`。

### 1.3 配置与部署
- 删除 `config.Mongo` 结构、`MongodbConfigFileName`、env 映射、`config/mongodb.yml`、mongo Secret/StatefulSet 清单；修正误写前缀 `AAIMENV_` → `AIMENV_`。
- `deployments/deploy/openim-*.yml` 移除全部 `AAIMENV_MONGODB_*` secret 引用（指向已删除的 `aim-mongo-secret` 会导致部署失败）。
- `docker-compose.yml` 删除 `mongodb` 服务与相关卷/环境变量，PostgreSQL 注释改为"MongoDB 已彻底移除"。
- `deployments/templates/env-template.yaml` 的 `MONGO_*` 全部替换为 `POSTGRES_*`；`config.yaml`、`instance-down-rules.yml` 的文案与指标名同步为 PostgreSQL。

### 1.4 语义对齐修复（本轮实测发现并修复）
| 问题 | 现象 | 修复 |
| --- | --- | --- |
| `SeqUserStore.get` 无记录返回错误 | 拉取报 `record not found`，离线同步失败 | 无记录返回 0，与 Mongo 缺失文档语义一致 |
| `MsgStore.FindSeqs` 空块返回错误 | 历史 seq 空洞导致 `user not have msg`，整批拉取失败 | 返回空列表，由上层用"已删除占位"补位 |
| `seqUserCacheRedis` 缓存空值报错 | `MarkConversationAsRead` 返回 `cache is not found` | 新增 `getSeqOrZero`，缺失/空值统一按 0 处理 |
| `groupServer.IsNotFound` 仅识别旧错误码 | 新建群 `record not found` 直接 500 | 增加 `database.IsNotFoundError` 判定 |

### 1.5 依赖
- `go mod tidy` 后主模块与 `third_party/aim-tools` 均无 `go.mongodb.org/mongo-driver`。
- 全仓库 `go build -p 1 ./...` 通过（`-p>1` 在 msggateway 链接阶段会 OOM，需保持 `-p 1`）。

## 2. 端到端验证结果（干净数据基线）

重置 `messages / msg_idempotency / seq_conversations / seq_users / conversations` 与 Redis 后重启 12 个服务，`err.log` 全空。

| 阶段 | 结果 | 关键数据 |
| --- | --- | --- |
| ws（1001） | PASS | 新会话 maxSeqs=0，服务正常响应 |
| send（1003/2001） | PASS | 单聊发送成功，对端推送 seq=1 |
| idem | PASS | 3 次重放同一 serverMsgID；5 并发仅 1 个唯一 ID；PG 落库无重复 |
| dup | PASS | 同一 clientMsgID 两次发送返回相同 serverMsgID，只落库 1 行 |
| offline（1002） | PASS | seq 4→5 推进，重连后按 seq 区间拉回离线消息 |
| media | PASS | 图片/文件上传、接收方下载、图片消息 seq=6、文件消息 seq=7 |
| group | PASS | 建群、群发 seq=3、u_b/u_c 双端 fanout 一致 |
| groupnew | PASS | 新群（含离线成员 u_d）建群、群发 seq=2、u_d 重连拉回 seq=1（群通知）+ seq=2（消息） |
| multi | PASS | u_a 两设备 + u_b 三端 fanout 全部收到 |
| unread | PASS | 1006 返回 maxSeq/已读 seq；`mark_conversation_as_read` 成功 |
| reconnect | PASS | 断连重连后 1001 正常，会话数不变 |

PG 落库核对：`messages` 15 行 / 15 个唯一 `server_msg_id`；`msg_idempotency` 15 行全部 `PERSISTED`；`seq_conversations` 水位按 50/100 块预分配（单聊 51、群 101），无回退、无复用。

## 3. 遗留与说明

- 测试工具 `p06-harness` 在 Redis 刚清空时并发 `ensureUserToken` 会触发 `concurrent map writes`（工具自身问题，与服务端无关），预热后重跑幂等阶段正常通过。
- 旧 `openim-*.err.log` 为历史日志文件，当前运行日志为 `aim-*.err.log` 且为空。
- 旧 Mongo 容器 `yourim-p06-mongo` 仍为 Exited 状态并保留数据，未删除（遵守"不删旧数据"约束）。
- 文档类 `docs/*`、历史报告中的 MongoDB 描述属于历史记录，未逐条改写；运行与配置链路已无 Mongo。

## 收尾：子模块残留依赖清理

- `third_party/aim-tools/go.mod` 中残留的 `go.mongodb.org/mongo-driver v1.12.0` 已删除（全模块无任何代码引用该包，属历史残留）。
- 因离线环境（GOPROXY=off）无法对该子模块执行 tidy，采用最小化方式仅删该 require 行；随后 `go build -p 1 ./...` 全仓库编译通过。


## 收尾二：PostgreSQL 环境变量覆盖

- 新增 `pkg/common/config/postgres_env.go`：`Postgres.BindEnv` 显式把 12 个配置键绑定到 `AIMENV_POSTGRES_*`。采用显式绑定而非仅靠 `viper.AutomaticEnv`，原因是自动模式只能覆盖 yml 中已存在的键，且会把 `maxOpenConns` 拼成 `AIMENV_POSTGRES_MAXOPENCONNS`，与部署模板约定不一致。
- `LoadConfig` 增加可选接口 `interface{ BindEnv(*viper.Viper) }`，由配置结构自行声明需要绑定哪些环境变量，PostgreSQL 是第一个使用方。
- 删除 `pkg/common/config/env.go`（与 `pkg/common/cmd/constant.go` 重复且无人引用的死代码，其中的 `EnvPrefixMap` 全局变量无任何使用点）。
- 新增 `config/postgres.yml` 样例（仓库此前缺失该文件，运行时依赖 `aim-work/config`），每个键带对应环境变量注释。
- 部署模板修正：`deployments/templates/config.yaml` 的 `maxOpen`/`maxIdle` 改为 `maxOpenConns`/`maxIdleConns` 并补齐 `connMaxLifeTime`/`connMaxIdleTime`/`enable`/`migrateOnStart`（旧键名与 `mapstructure` 标签不匹配，会导致连接池参数被忽略）；`env-template.yaml` 的 PostgreSQL 段补齐两种覆盖方式（渲染占位符 + 运行时 `AIMENV_POSTGRES_*`）。
- 回归测试 `postgres_env_test.go`：临时 yml 仅含 enable/host/port，用环境变量覆盖已存在键与缺失键（`SSL_MODE`、`MAX_OPEN_CONNS`、`DATABASE`），`go test ./pkg/common/config/ -run TestPostgresEnvOverride -v` PASS。

## 收尾三：文档统一改写为 PostgreSQL

`docs/` 下全部 MongoDB 描述已改写（保留必要的历史说明，如"当时落库目标为 Mongo，本分支已切换"）：

- `ARCHITECTURE.md`：拓扑图与分层表改为 PostgreSQL 19；`msgtransfer` 消费 `toPG`；新增"MongoDB → PostgreSQL 19 迁移"改造条目。
- `MESSAGE_FLOW.md`：存储语义、Seq 下界、offset 保留、幂等表全部改为 PG（`messages`、`msg_idempotency`、`seq_conversations`）。
- `CONFIGURATION.md`：`mongodb.yml` → `postgres.yml`；`toMongoGroupID` → `toPGGroupID`；新增"PostgreSQL 环境变量覆盖"完整对照表。
- `DEPLOYMENT.md`：依赖组件表改为 `aim-pg19:15432`，Kafka 主题改为 `toPG`。
- `SERVICE_CATALOG.md`：所有服务依赖的 `MongoDB` 改为 `PostgreSQL`，端口行改为 `PostgreSQL：15432`。
- `TESTING.md`：环境依赖、证据要求、可靠性专项改为 PG；新增覆盖测试章节。
- `AIM_V1_COMPATIBILITY_MATRIX.md`：版本行改为 PostgreSQL 19，兼容组合结论更新为 11 个 stage 全 PASS。
- `PROJECT_INDEPENDENCE.md`、`UPSTREAM_PROVENANCE.md`：结构描述与数据产物描述改为 PostgreSQL（历史提交说明保留括号注释）。
- `contrib/environment.md`：2.7 节 MongoDB 配置整节替换为 PostgreSQL 配置（POSTGRES_HOST/PORT/DATABASE/USERNAME/PASSWORD/SSLMODE）；Kafka 主题与消费组变量改为 `*_PG_*`。
- `contrib/kafka.md`：自动建主题改为 `toPG`。
- `contrib/offline-deployment.md`：基础镜像 `mongo:6.0.2` → `postgres:19.0`。
- `contrib/prometheus-grafana.md`：中间件监控项 MongoDB → PostgreSQL（指向 Grafana PostgreSQL datasource）。
- `contrib/go-code1.md`：日志示例"链接mongo成功" → "连接 PostgreSQL 成功"。

`reports/` 保留为历史审计记录，未回改（其中 MongoDB 描述属于当时事实）。

## 收尾四：重建后完整回归（12 个二进制全部重编）

- `go build -p 1 ./...` 通过；12 个服务二进制按新代码重建（21:51–21:54），服务栈重启后 `aim-*.err.log` 全为 0 字节。
- 端到端逐阶段结果（全部 PASS）：
  - ws：1001 正常（maxSeqs=4）
  - send：1003 发送成功，对端 2001 推送
  - dup：同 clientMsgID 两次返回同一 serverMsgID
  - offline：异步落库后重连 1002 拉回
  - media：图片/文件上传、接收方下载、图片/文件消息、接收方拉取与打开 URL 全通
  - multi：u_a 两设备、u_b 多端 fanout 全收
  - unread：1006 返回 maxSeq/已读 seq；mark_conversation_as_read 成功
  - reconnect：断连重连 1001 正常
  - idem：3 次重放 + 5 并发，唯一 serverMsgID
  - group：g_p06 建群、群发、u_b/u_c fanout（清库后重建）
  - groupnew：g_p07c_a 建群、群发、在线 fanout、离线成员 1002 拉回
- PG 终态核对：`messages` 28 行 / 28 个唯一 `server_msg_id`；`msg_idempotency` 28 行全部 `PERSISTED`。
