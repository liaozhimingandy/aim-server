# AIM 项目独立性验收报告（AIM_PROJECT_INDEPENDENCE_REPORT）

- 执行时间：2026-12-11
- 验收对象：`aim-core-sdk`、`aim-server`

## 1. Git 独立性

| 检查项 | aim-core-sdk | aim-server | 结论 |
|---|---|---|---|
| 独立 `.git` 目录 | 是（`git clone --no-hardlinks` 后自持对象库） | 是 | PASS |
| `git remote -v` | 空 | 空 | PASS，无 OpenIM 远程 |
| 本地分支 | 仅 `main` | 仅 `main` | PASS |
| 远程跟踪分支 | 无 | 无 | PASS，无 upstream 跟踪 |
| 主分支 | `main` = `5f8f206f` | `main` = `8258b8b1` | PASS |
| 版本标签 | `v0.1.0`（指向基线提交） | `v0.1.0`（指向基线提交） | PASS |
| 历史来源可追溯 | `d6e0b549` 在历史中 | `865bb895`/`a5f16a37`/`5c77d646`/`649c1743` 在历史中 | PASS（保留来源不等于跟踪上游） |
| 自动同步脚本 | 无 | 无 | PASS |
| 上游同步 CI | 无（`.github/` 原样保留，无 OpenIM 同步工作流） | 无 | PASS |
| submodule 依赖 OpenIM | 无 | 无 | PASS |

## 2. 代码独立性

| 检查项 | 结果 |
|---|---|
| SDK 独立编译 | PASS（`CGO_ENABLED=0 go build ./...`） |
| Server 独立编译 | PASS（全部 12 入口） |
| 独立测试可执行 | PASS（`go test ./...` 已实际运行，结果见各自报告） |
| 文档不依赖 OpenIM 维护流程 | PASS（README/docs 均为 AIM 自有说明；原 README 副本标注来源） |
| AIM 版本号独立 | PASS（`AIM_VERSION` = 0.1.0） |
| 协议与兼容基线独立 | PASS（`docs/AIM_V1_COMPATIBILITY_MATRIX.md`） |
| 构建产物命名 | 二进制仍为 `aim-*`（本轮不改，避免影响部署脚本）；镜像/容器命名在 AIM 部署文件中为 `aim-*` |

## 3. 上游解耦声明

已在两仓库 `docs/PROJECT_INDEPENDENCE.md` 明确：

- AIM 为独立项目，独立开发、独立维护、独立演进。
- 不再配置 OpenIM upstream，不同步、不自动合并、不 cherry-pick。
- OpenIM 仅作为历史代码来源，其版本不作为 AIM 升级依据。
- AIM 可自主调整 module path、协议、Gateway、RPC、存储方案（本轮未做）。

## 4. 已知偏离与待决

1. Go module path 与包名仍为 `github.com/openimsdk/...`，未改名。属“品牌化未完成”，不影响独立性，改名需独立影响评估。
2. 二进制名仍为 `aim-api` 等，属兼容性保留。
3. `AIM_VERSION` 而非 `VERSION`，原因：Windows 大小写不敏感且根目录已有 `version/` 目录。
4. 源仓库保持原状（分支、tag、工作区未改动），符合“不修改原始仓库”约束。

## 5. 结论

两个仓库在 Git、构建、测试、版本、文档层面均已脱离 OpenIM 上游跟踪，满足 AIM 独立项目基线要求。品牌化（module path、二进制名）为后续独立事项。
