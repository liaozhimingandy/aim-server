# AIM Server CI 实施说明

## 1. 目标与边界

为 `aim-server` 建立独立 GitHub Actions CI/CD。CI 负责编译全部服务、单元测试、静态检查、PostgreSQL/Redis/Kafka/MinIO 集成测试、Linux 双架构构建、Docker 镜像构建与启动检查、产物归档与安全扫描。

不修改数据库迁移、消息协议、Seq/幂等业务规则、服务拆分和生产部署方式。

## 2. Workflow 清单

| 文件 | 触发 | 作用 |
|---|---|---|
| `.github/workflows/ci.yml` | `workflow_call`、PR→main、非 main push、手动、每周日 19:00 UTC | 单元/静态检查与四类集成测试；main 事件调用完整构建 |
| `.github/workflows/main.yml` | push→main | 调用 `ci.yml`，保证主分支完整 CI |
| `.github/workflows/build.yml` | `workflow_call`、`workflow_dispatch` | Linux amd64/arm64 全服务、Docker amd64/arm64、产物与摘要 |
| `.github/workflows/release.yml` | push tag `v*` | Tag 校验、全量测试、完整构建、Release Artifact 草稿 |
| `.github/workflows/security.yml` | PR→main、push main、每周一 04:17 UTC、手动 | Dependency Review、govulncheck、CodeQL |

`workflows-disabled/` 保留旧 OpenIM 工作流，不再触发；未删除。

## 3. 触发与并发

- PR 到 main：`go-test`、`go-vet`、四个集成 job。
- 功能分支 push：基础 CI。
- main push：`main.yml` 调用 `ci.yml`；`ci.yml` 的 `build` job 调用 `build.yml`，`build_docker=true`。
- Tag `v*`：Release 工作流，`cancel-in-progress: false`。
- 手动：CI、Build、Security 均可 `workflow_dispatch`。
- 定时：CI 与 Security 各每周一次。
- 并发按 workflow + ref；PR 旧运行可取消。

## 4. Runner 与 Go

| 项目 | 配置 |
|---|---|
| 单元测试、集成测试、构建 | `ubuntu-latest` |
| Go | `actions/setup-go` 读取 `go-version-file: go.mod`，缓存开启 |
| 声明版本 | `go 1.27.0` |
| 本地验证 | `go1.27.5 windows/amd64` |
| CGO | `CGO_ENABLED=0` |

Server 为纯 Linux 服务端部署，未引入 Windows/macOS Runner。

## 5. CI Job

| Job | 内容 |
|---|---|
| `go-test` | `go build ./...`、`go test ./...`、覆盖率 |
| `go-vet` | `go vet ./...` |
| `postgres-integration` | `postgres:19.0`，`AIM_PG_DSN`，Migration + Seq + 幂等 + 消息存储 |
| `redis-integration` | `redis:7.0.0`，连接、读写、Lua、序列、重连 |
| `kafka-integration` | `apache/kafka:3.9.1`，Topic、生产、消费、提交 |
| `minio-integration` | 固定 MinIO 镜像，Bucket、上传、下载、完整性、删除 |
| `linux` | amd64/arm64 全部 cmd 入口与辅助工具 |
| `docker` | buildx 构建 amd64 镜像，启动 `aim-api`，HTTP 与容器状态检查 |
| `docker-arm64` | QEMU + buildx 输出 linux/arm64 OCI tar，校验 manifest |
| `summary` | 成功/失败/跳过/取消、产物文件数；失败退出 1 |

## 6. 服务入口发现

`scripts/ci/build-binaries.sh` 使用 `find cmd -type f -name main.go` 自动发现入口，避免照搬旧 OpenIM 清单。

实际 13 个入口：
- 12 个正式服务：`aim-api`、`aim-crontask`、`aim-msggateway`、`aim-msgtransfer`、`aim-push`、`aim-rpc-auth`、`aim-rpc-conversation`、`aim-rpc-friend`、`aim-rpc-group`、`aim-rpc-msg`、`aim-rpc-third`、`aim-rpc-user`。
- 1 个工具：`aim-cmdutils`。

另构建 `check-free-memory`、`check-component`。

## 7. Docker

- 使用 Go 1.27 多阶段构建，`ARG TARGETOS/TARGETARCH` 支持 buildx。
- builder 内运行 `scripts/ci/build-binaries.sh`，产出 `/openim-server/_output/bin/platforms/<os>/<arch>`。
- 运行镜像保留原 mage 启动入口 `mage start && tail -f /dev/null`。
- CI 直接运行镜像默认入口 `mage start`，启动全部服务，再检查 API 健康状态；不使用 ENTRYPOINT 覆盖。
- CI 仅构建与验证，不登录镜像仓库、不推送。

## 8. 产物

- `aim-server-<sha>-linux-amd64`
- `aim-server-<sha>-linux-arm64`
- `aim-server-<sha>-docker`
- `aim-server-<sha>-docker-arm64`
- `aim-server-release-<tag>`（Release）

每个目录含 `build-info.json`、`SHA256SUMS`；Docker 目录还含 `container.log`、`container-inspect.json`、`image-inspect.json`。

## 9. 安全

- 默认 `contents: read`。
- CodeQL 单独授予 `security-events: write`、`actions: read`。
- 服务容器密码仅用于临时 CI，非生产凭据。
- fork PR 不访问 Secrets。
- 所有 Action 固定 SHA。
- Dependabot 每周更新 `github-actions`、`docker`、`gomod`。

## 10. 当前限制

- 无 Git remote，未真实运行。
- 本机 Docker 引擎不可用，镜像未本地构建。
- Docker 默认 `mage start` 全量编排未在 CI 验证；CI 只验证 `aim-api` 单服务。
- Kafka 测试覆盖投递和提交调用，但未回读 broker 已提交 offset，也未做 broker 故障注入。
