# AIM Server

AIM Server 是 AIM 即时通讯系统的服务端。当前以 Go 服务端作为生产基线，Rust 重构暂缓；服务端、Go SDK 与 Web 客户端可独立构建、独立发布。

- 当前版本：`v0.1.0`（独立项目基线，非正式发布版本）
- 语言/工具链：Go 1.27
- 许可证：Apache License 2.0，详见 `docs/LEGAL_AND_LICENSES.md`
- 上游来源与版权归属：详见 `docs/UPSTREAM_PROVENANCE.md` 与 `NOTICE`

## 能力现状

| 能力 | 状态 |
| --- | --- |
| 注册 / 登录 / Token 校验 | 已实现，已运行验证 |
| 好友关系、单聊文本消息 | 已实现，已运行验证 |
| 群聊、会话、历史消息与 Seq 同步 | 已实现，已运行验证 |
| 图片 / 文件消息（RustFS + S3 + third-rpc） | 已实现，隔离环境已运行验证 |
| 好友 / 群组二维码邀请（独立 `aim-rpc-qr` + PostgreSQL） | 已实现，生产环境已运行验证 |
| 静态服务发现（无 etcd） | 已实现，已运行验证 |
| Kafka 多分区消费确认 | 已实现，故障注入验证通过 |
| Seq 最小安全防线 | 已实现，存在剩余风险 |
| ClientMsgID 幂等 | 已实现，重复提交验证通过 |
| 七个 RPC 合并为单容器部署 | 已实现，隔离环境验证通过 |
| DLQ、恢复扫描、消息状态一致性全量改造 | 未实现（不在当前基线范围） |

## 构建

本地产出二进制：

```bash
bash scripts/ci/build-binaries.sh "_output/bin/platforms/linux/amd64" linux amd64
```
```

产物路径为 `_output/bin/platforms/linux/amd64/aim-*`。

本地产出容器镜像：

```bash
docker build -t aim-server:local .
```

镜像内服务端根目录固定为 `/aim-server`，二进制位于 `/aim-server/_output/bin/platforms/<os>/<arch>/`，入口为 `/aim-server/_output/bin/aim-mage`。

Windows 本机快速编译：

```powershell
go build ./...
go build -o bin/aim-api.exe .\cmd\aim-api
go build -o bin\aim-msggateway.exe .\cmd\aim-msggateway
```

运行：各进程均需 `-c <config 目录>`，详细步骤见 `docs/DEPLOYMENT.md`。

## 目录结构

```text
cmd/                     服务入口（api、msggateway、msgtransfer、push、crontask、rpc/*）
internal/                业务实现（api、msggateway、msgtransfer、push、rpc/*、qr、rtc、tools）
pkg/                     公共库
config/                  配置模板
deploy/                  部署资产（单容器方案、监控栈）
deployments/             Kubernetes / Helm 部署模板
docs/                    项目文档
reports/                 迁移清单与基线测试报告
scripts/ci/              CI 构建脚本
```

## 文档

- `docs/ARCHITECTURE.md` — 服务架构与模块边界
- `docs/DEPLOYMENT.md` — 部署方式
- `docs/SERVICE_CATALOG.md` — 服务、端口、依赖
- `docs/MESSAGE_FLOW.md` — 消息写入、投递、消费链路
- `docs/CONFIGURATION.md` — 配置项与静态服务发现
- `internal/rpc/qr/README.md` — QR 邀请凭证模块（架构、HTTP/gRPC 接口、数据表、并发与测试）
- `docs/TESTING.md` — 构建与测试方法
- `docs/PROJECT_INDEPENDENCE.md` — 项目独立性说明
- `docs/LEGAL_AND_LICENSES.md` — 许可证与义务
- `docs/UPSTREAM_PROVENANCE.md` — 代码来源与追溯

---

## 文档入口（2026-12-28 新增）

本项目全部工程文档已统一到 `D:\temp\im\docs`，请从这里开始：

- 统一入口：[`docs/README.md`](../../docs/README.md)
- 全量索引：[`docs/DOCUMENTATION_INDEX.md`](../../docs/DOCUMENTATION_INDEX.md)
- 文档标准与治理：[`docs/DOCUMENTATION_STANDARDS.md`](../../docs/DOCUMENTATION_STANDARDS.md)
- 架构：[`docs/architecture/SYSTEM_ARCHITECTURE.md`](../../docs/architecture/SYSTEM_ARCHITECTURE.md)
- 接口：[`docs/api/API_OVERVIEW.md`](../../docs/api/API_OVERVIEW.md) / [`docs/api/WEBSOCKET_PROTOCOL.md`](../../docs/api/WEBSOCKET_PROTOCOL.md)
- 数据库：[`docs/database/DATABASE_SCHEMA.md`](../../docs/database/DATABASE_SCHEMA.md)
- SDK：[`docs/sdk/SDK_API_REFERENCE.md`](../../docs/sdk/SDK_API_REFERENCE.md)
- 部署：[`docs/deployment/DEPLOYMENT_OVERVIEW.md`](../../docs/deployment/DEPLOYMENT_OVERVIEW.md)
- 排障：[`docs/operations/OPERATIONS_AND_TROUBLESHOOTING.md`](../../docs/operations/OPERATIONS_AND_TROUBLESHOOTING.md)

> 本仓库 `docs/` 内的既有文档保持原位；与统一文档冲突时，以统一文档 + 代码为准（差异见 `docs/audit/DOCUMENTATION_AUDIT_REPORT.md`）。
