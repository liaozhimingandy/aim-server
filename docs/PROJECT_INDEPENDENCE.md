# 项目独立性说明（aim-server）

## 1. 定位

`aim-server` 是 AIM 即时通讯系统的服务端仓库，独立维护、独立发布、独立演进。代码初始技术基础来自 OpenIM Server（Apache-2.0），此后来源仅作为历史记录，不再是开发上游。

## 2. 独立性事实

| 项 | 状态 |
| --- | --- |
| 独立 Git 仓库（自有 `.git`） | 是，`D:\temp\im\workspace\aim-server` |
| 远程配置 | 无任何 remote（`git remote -v` 为空） |
| 上游分支跟踪 | 无（无 `refs/remotes/*`、无 upstream 配置） |
| 上游同步脚本 / CI | 无 |
| 主分支 | `main`，基线 `649c1743` |
| 自有版本 | `AIM_VERSION` = `0.1.0`，tag `v0.1.0` |
| 协议/依赖改动 | 无（保持既有 gRPC/HTTP/WS 协议与 PostgreSQL/Redis/Kafka 结构） |

历史提交中保留原始 OpenIM 提交信息，用于追溯代码来源；这不构成上游跟踪。

## 3. 后续演进原则

- 技术决策以 AIM 自身需求为准，不以兼容 OpenIM 新版本为目标。
- 允许逐步进行：Go module path 调整、HTTP API 契约调整、RPC 接口调整、消息链路重构、存储模型调整、服务拆分/合并。
- 任何破坏兼容性的变更必须提供迁移说明并在 `AIM_V1_COMPATIBILITY_MATRIX.md` 更新协议版本。
- 升级依赖或引入新组件需通过 AIM 自己的构建与联合测试。

## 4. 本次未做的改名（有意保留）

为控制风险，以下标识保持原样，不视为“独立性未完成”：

- Go module path `github.com/openimsdk/open-im-server/v3`
- 可执行文件名 `aim-*`、Docker 镜像名 `aim/aim-rpc-all`
- 配置键名、gRPC 方法名、数据库字段、HTTP 路由、错误码
- 代码内嵌版本字符串（仍为上游基线值，另由 `AIM_VERSION` 文件承载 AIM 版本）

如需改名，须单独评估对 SDK、客户端、配置、部署脚本、监控的全部引用点。

## 5. 与 SDK 的关系

- `aim-core-sdk` 与 `aim-server` 为两个独立仓库，分别维护版本。
- 二者通过 `AIM_V1_COMPATIBILITY_MATRIX.md` 记录已验证可用的组合。
- 联合测试必须使用两个仓库各自的确定 Commit，结果绑定 SHA。

