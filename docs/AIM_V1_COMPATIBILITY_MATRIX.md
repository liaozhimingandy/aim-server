> 说明：本文件记录迁移前的历史基线。对象存储已在后续变更中从 MinIO 迁移为 RustFS，当前部署与配置以 `docs/OBJECT_STORAGE.md` 为准。

# AIM V1 兼容性矩阵（AIM_V1_COMPATIBILITY_MATRIX）

本文件记录 AIM 自有版本基线的组件组合与验证环境。基线状态为 **v0.1.0 预发布基线**，不代表正式 V1 发布。

| 项目 | 内容 |
|---|---|
| SDK 仓库 | `aim-core-sdk`（`D:\temp\im\workspace\aim-core-sdk`） |
| SDK Commit | `5f8f206ff16de81d064d3cc96a47cebd6e427ebc` |
| SDK 版本 | `0.1.0`（`AIM_VERSION`，tag `v0.1.0`） |
| 源码来源 | AIM SDK Core `d6e0b549`（tag `v3.8.3-patch.15`） |
| Server 仓库 | `aim-server`（`D:\temp\im\workspace\aim-server`） |
| Server Commit | `8258b8b1918ca9c3c112eee1ad4bba1724010273` |
| Server 版本 | `0.1.0`（`AIM_VERSION`，tag `v0.1.0`） |
| 源码来源 | AIM Server `649c1743`（p07/p07c-reliability） |
| 协议版本 | 沿用 AIM v3 protobuf / WebSocket 协议（`github.com/liaozhimingandy/protocol`），未改动 |
| Go 版本（SDK） | Go 1.27.5（模块声明 go 1.27.0） |
| Go 版本（Server） | Go 1.27.5（模块声明 go 1.27.0） |
| PostgreSQL 版本 | 19.x（容器 `aim-pg19`，库 `aim`，端口 15432） |
| Redis 版本 | 7-alpine（容器 `yourim-p06-redis`） |
| Kafka 版本 | apache/kafka:3.9.0（容器 `yourim-p06-kafka`，toRedis 2 分区 / toPG 1 分区） |
| MinIO 版本 | 本地镜像 `aim/minio:local`（10005 API / 10006 控制台） |
| 操作系统（验证） | Windows 11 + PowerShell 7.6.4；Docker Desktop |
| 服务发现 | 静态发现（`enable: static`），未依赖 etcd |

## 版本规则

1. SDK 与 Server 分别维护版本号，不要求同步发布。
2. 每次 SDK 或 Server 升级，必须在 AIM 自有环境重跑联合兼容测试后才能更新本矩阵。
3. 协议重大变更必须显式版本化，并提供迁移说明。
4. 不再以 AIM 上游版本作为升级依据；上游标签仅作历史来源记录。

## 已验证的兼容组合

| 组合 | 结论 | 依据 |
|---|---|---|
| SDK v0.1.0 + Server v0.1.0 + PostgreSQL 19 + Redis 7 + Kafka 3.9.0 + MinIO(本地) | PASS（核心业务闭环，11 个端到端 stage 全通过） | `AIM_MONGO_REMOVAL_AND_E2E_REPORT.md` |

## 已知不兼容/未验证

- 64 位 CGO 构建在本机不可用（仅 32 位 MinGW gcc 6.3）；SDK 的 sqlite 依赖在 `CGO_ENABLED=0` 下为 stub。
- Android / iOS / WASM 未实际构建与测试，不能宣称兼容。
- PostgreSQL 19 已成为唯一消息存储，MongoDB 已彻底移除；旧 Mongo 数据未迁移，历史数据迁移不在本次范围。

