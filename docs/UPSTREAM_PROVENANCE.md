# 上游来源与追溯（aim-server）

## 1. 来源

| 项 | 值 |
| --- | --- |
| 原始项目 | OpenIM Server（github.com/openimsdk/open-im-server） |
| 原始许可证 | Apache License 2.0 |
| 迁移源目录 | `D:\temp\im\workspace\open-im-server` |
| 上游基线 Commit | `865bb895`（Update version to v3.8.3-patch.15） |
| 迁移时源仓库 HEAD | `649c17437e09bf400dd0462ad14948cf7502fb56` |

## 2. 纳入本仓库的 AIM 提交链

| Commit | 内容 |
| --- | --- |
| `a5f16a37` | 静态服务发现（移除 etcd 运行时依赖），新增 `pkg/common/discoveryregister/static` |
| `5c77d646` | msgtransfer：写入失败时保留 toPG offset，避免丢消息（当时落库目标为 Mongo，本分支已切换为 PostgreSQL） |
| `db956358` | toRedis 按分区消费确认，失败分区不回退 |
| `c490d7cb` | Seq 最小安全防线（min_seq/max_seq 不自减） |
| `ac7a14fb` | ClientMsgID 幂等（`msg_idempotency` + 唯一索引 + 状态机） |
| `dfc9743c` | Seq 防线补强（运行时回退检测、索引冲突兼容） |
| `649c1743` | RPC 七服务单容器部署资产 `deploy/aim-rpc-consolidation` |

分支 `p07/static-discovery-patch` 指向 `a5f16a37`，是上述链的祖先，已完整包含在主分支中，无遗漏功能。

## 3. 未迁移内容

| 内容 | 原因 |
| --- | --- |
| 运行时日志、PostgreSQL/Redis/Kafka 数据 | 运行时产物，不属于源码 |
| 编译产物（`bin/`） | 可重建 |
| 原仓库远程配置与上游分支引用 | 独立性要求，已移除 |
| 原仓库其余分支（`main` 的上游内容已包含在历史中） | 无 AIM 成果，保留历史可追溯即可 |

## 4. 追溯方式

```powershell
git log --oneline            # 基线 → 上游历史完整可见
git show a5f16a37            # 逐条查看 AIM 改造提交
git log --grep 'P0.7-C'      # 定位 AIM 可靠性改造
```

原始 README/CHANGELOG 副本保留在 `docs/upstream/`，用于说明来源与历史品牌信息。

