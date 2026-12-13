# AIM Server 迁移清单（SERVER_MIGRATION_MANIFEST）

- 执行时间：2026-12-11
- 源仓库：`D:\temp\im\workspace\open-im-server`（分支 `p07/p07c-reliability`，HEAD `649c1743`，工作区干净）
- 目标仓库：`D:\temp\im\workspace\aim-server`（独立 Git 仓库，main = `8258b8b1`，tag `v0.1.0`）
- 迁移方式：`git clone --no-hardlinks` → 移除 `origin` → 删除本地分支 `p07/p07c-reliability`、`p07/static-discovery-patch` → `checkout -B main 649c1743`

## 1. 源仓库基线核对

| 项 | 实际值 |
|---|---|
| 当前分支 | `p07/p07c-reliability` |
| HEAD | `649c17437e09bf400dd0462ad14948cf7502fb56` |
| 上游基线 | `865bb895` |
| 改造链 | `a5f16a37`（静态服务发现）→ `5c77d646`（toMongo 消费确认）→ `db956358` → `c490d7cb` → `ac7a14fb` → `dfc9743c`（Seq 防线补强）→ `649c1743`（RPC 七服务整合） |
| 工作区 | 干净，无未提交修改、无未跟踪有效文件 |
| 其他分支 | `p07/static-discovery-patch` 内容已并入 p07c 链，无额外待迁移成果 |

> 目录名注意：任务书写作 `aim-server`，实际为 `open-im-server`。

## 2. 文件级迁移对照（按目录）

迁移共 793 个受控文件，逐目录对照：

| 源路径 | 目标路径 | 是否迁移 | 内容调整 | 说明 |
|---|---|---|---|---|
| `cmd/` | 同名 | 是 | 无 | 12 个服务入口（api/gateway/msgtransfer/push/crontask/7 rpc） |
| `internal/` | 同名 | 是 | 无 | api、msggateway、msgtransfer、push、rpc 各服务、tools |
| `pkg/` | 同名 | 是 | 无 | 存储、缓存、Kafka、发现、配置、batcher 等 |
| `config/` | 同名 | 是 | 无 | 配置模板（含静态发现模板） |
| `deploy/` | 同名 | 是 | 无 | `aim-rpc-consolidation/` 七服务单容器部署与脚本 |
| `deployments/`、`docker-compose.yml`、`Dockerfile` | 同名 | 是 | 无 | 容器部署文件 |
| `build/`、`scripts/`、`bootstrap.sh`、`bootstrap.bat`、`install.sh`、`magefile*.go`、`start-config.yml` | 同名 | 是 | 无 | 构建与启动脚本 |
| `tools/`（含 `seq` 工具、`yamlfmt`） | 同名 | 是 | 无 | 运维工具 |
| `test/`（含 `e2e`） | 同名 | 是 | 无 | 集成测试 |
| `go.mod`、`go.sum` | 同名 | 是 | 无 | 模块路径保持 `github.com/openimsdk/open-im-server/v3`，go 1.22.7 |
| `LICENSE` | 同名 | 是 | 无 | Apache-2.0 原文保留 |
| `NOTICE` | 同名 | 是（新增） | — | 声明衍生自 OpenIM Server，不改变许可证 |
| `README.md`、`README_zh_CN.md` | 保留 | 是 | AIM README 作为主入口，原 README 副本置于 `docs/upstream/` | 来源可追溯 |
| `CHANGELOG.md`、`CONTRIBUTING*.md`、`CODE_OF_CONDUCT.md` | 保留 | 是 | 未改动 | 历史文档 |
| `AIM_VERSION` | 新增 | — | — | `0.1.0` |
| `docs/` | 新增 | — | — | 9 篇 AIM 文档 + 兼容矩阵 |
| `reports/` | 新增 | — | — | 迁移、测试、独立性、风险报告 |
| `.github/` | 保留 | 是 | 未改动 | 未建立任何 OpenIM 上游同步工作流 |

## 3. 已确认的 AIM 改造成果（均在新仓库代码中）

| 成果 | 位置/提交来源 | 核对方式 |
|---|---|---|
| 静态服务发现（移除 etcd 依赖） | `pkg/common/discoveryregister`、`config/` | 代码存在，运行时 `discovery.yml: enable: static` 生效 |
| RPC 七服务单容器整合 | `deploy/aim-rpc-consolidation/`（`649c1743`） | 目录与 compose、健康检查脚本存在 |
| Seq 最小安全防线 | `pkg/common/storage/database/mgo/seq_conversation.go`（`dfc9743c` 等） | `ensureSeqHighWatermark`、`knownMax`、唯一索引代码存在 |
| ClientMsgID 幂等（msg_idempotency、RESERVED→SEQ_ASSIGNED→PERSISTED） | `internal/rpc/msg/`、`pkg/common/storage/` | 集合与状态字段在运行时数据中可见（35 条 PERSISTED） |
| toMongo 消费确认修复 | `5c77d646` | 代码存在；本轮消息落库无丢失/重复 |
| toRedis 消费确认、batcher 结果隔离、多分区确认 | `internal/msgtransfer/`、`pkg/tools/batcher` | 代码存在；本次仅单分区 toMongo，多分区故障注入沿用 P0.7-C 结论，本轮未重做 |
| 媒体链路（MinIO + rpc-third） | `internal/rpc/third/` | 运行时上传/下载验证通过 |
| DLQ / 恢复扫描 | 未完成 | 代码中无完整实现，本轮按要求不实现 |

> 说明：静态服务发现分支 `p07/static-discovery-patch` 按约束保留在源仓库，不合并不删除；新仓库只保留 `main`。

## 4. 未迁移与遗留

- 日志、Docker 卷数据、Mongo/Redis/Kafka 运行时数据：不迁移（属环境数据，不属于代码基线）。
- 编译产物（`bin/`）：不迁移，测试时在新仓库重新构建到 `aim-work\bin\`。
- `docs/upstream/` 中 `CHANGELOG` 关联的软链目标未复制成功，已作为已知项记录（不影响构建）。

## 5. 结论

Server 侧全部有效代码（含静态发现、七服务整合、Seq 防线、幂等改造、媒体链路）完整迁移，未发现遗漏；许可证与来源保留；独立仓库基线建立。
