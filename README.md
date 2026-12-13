# AIM Server

AIM Server 是 AIM 即时通讯系统的服务端，基于 OpenIM Server 3.8.3 分支代码建立初始技术基础，自此由 AIM 独立维护、独立发布、独立演进。

- 当前版本：`v0.1.0`（独立项目基线，非正式发布版本）
- 基线 Commit：`649c1743`
- 语言/工具链：Go 1.27（`go.mod` 声明 go 1.27.0）
- 许可证：Apache License 2.0（继承自原始代码，详见 `docs/LEGAL_AND_LICENSES.md`）

## 能力现状（截至本基线）

| 能力 | 状态 |
| --- | --- |
| 注册 / 登录 / Token 校验 | 已实现，已运行验证 |
| 好友关系、单聊文本消息 | 已实现，已运行验证 |
| 群聊、会话、历史消息与 Seq 同步 | 已实现，已运行验证 |
| 图片 / 文件消息（MinIO + third-rpc） | 已实现，隔离环境已运行验证 |
| 静态服务发现（无 etcd） | 已实现，已运行验证 |
| Kafka 多分区消费确认（toRedis / toMongo） | 已实现，故障注入验证通过 |
| Seq 最小安全防线（不复用已持久化 Seq） | 已实现，存在剩余风险 |
| ClientMsgID 幂等 | 已实现，重复提交验证通过 |
| 七个 RPC 合并为单容器部署 | 已实现，隔离环境验证通过 |
| DLQ、恢复扫描、消息状态一致性全量改造 | 未实现（不在本基线范围）|

## 目录结构

```
cmd/                     服务入口（api、msggateway、msgtransfer、push、crontask、rpc/*）
internal/                业务实现（api、msggateway、msgtransfer、push、rpc、crontask…）
pkg/                     公共库（config、discoveryregister/static、mq、storage…）
config/                  配置模板（含 discovery.yml 静态发现配置）
deploy/                  部署资产（aim-rpc-consolidation 单容器方案、minio 镜像）
docs/                    AIM 项目文档（架构、部署、服务目录、消息流、配置、测试、独立性、法务）
reports/                 迁移清单与基线测试报告
version/                 版本号文件
```

## 快速开始

构建（离线 Go 环境示例）：

```powershell
$env:GOFLAGS='-mod=mod'; $env:GOPROXY='off'; $env:GOSUMDB='off'
go build ./...
go build -o bin/aim-api.exe         .\cmd\aim-api
go build -o bin/aim-msggateway.exe  .\cmd\aim-msggateway
go build -o bin/aim-msgtransfer.exe .\cmd\aim-msgtransfer
go build -o bin/aim-push.exe        .\cmd\aim-push
go build -o bin/aim-rpc-auth.exe    .\cmd\aim-rpc\aim-rpc-auth
# 其余 RPC：conversation / friend / group / msg / third / user 同法
```

运行：各进程均需 `-c <config 目录>`，详细步骤见 `docs/DEPLOYMENT.md`。

## 文档

- `docs/ARCHITECTURE.md` — 服务架构与模块边界
- `docs/DEPLOYMENT.md` — 部署方式（原生进程 / 单容器 RPC）
- `docs/SERVICE_CATALOG.md` — 服务、端口、依赖
- `docs/MESSAGE_FLOW.md` — 消息写入、投递、消费链路
- `docs/CONFIGURATION.md` — 配置项与静态服务发现
- `docs/TESTING.md` — 构建与测试方法
- `docs/PROJECT_INDEPENDENCE.md` — 项目独立性说明
- `docs/LEGAL_AND_LICENSES.md` — 许可证与义务
- `docs/UPSTREAM_PROVENANCE.md` — 代码来源与追溯
- `docs/AIM_V1_COMPATIBILITY_MATRIX.md` — SDK/Server 兼容基线
