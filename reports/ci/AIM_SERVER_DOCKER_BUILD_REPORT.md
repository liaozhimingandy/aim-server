# AIM Server Docker 构建报告

## 1. 结论

Dockerfile 已完成静态审查和最小兼容修复，但**没有构建出镜像**。本机 Docker Desktop 引擎不可用，GitHub Actions 云端也未执行。

## 2. Dockerfile 变更

| 项目 | 变更 |
|---|---|
| Builder 基础镜像 | `golang:1.22-alpine` → `golang:1.27-alpine` |
| 多架构 | 增加 `ARG TARGETOS/TARGETARCH`，builder 内重新声明 |
| 服务构建 | 不再依赖 `mage build`，改为 `scripts/ci/build-binaries.sh` 编译全部入口 |
| 旧 gomake | 移除 `go get github.com/openimsdk/gomake` |
| Mage | 固定安装 `github.com/magefile/mage@v1.15.0` |
| 运行镜像 | 保留 Go 1.27 Alpine，安装 bash、ca-certificates、curl |
| 健康检查 | `curl` 请求 API 根路径，接受 404 |
| 启动入口 | 保留 `mage start && tail -f /dev/null` |

## 3. 多架构设计

- amd64：`docker/build-push-action` 构建并 `load` 到 Runner。
- arm64：`setup-qemu-action` + `setup-buildx-action`，`--platform linux/arm64`，输出 OCI tar。
- 构建参数：`VERSION`、`GIT_COMMIT`、`BUILD_TIME`，已修正为真实 UTC 构建时间，不再使用 run id 冒充时间。
- Label：写入 OCI title/version/revision/created。

## 4. 启动验证设计

CI Docker job 启动临时 PostgreSQL 19、Redis、Kafka 服务容器，并用独立 `docker run ... server /data` 启动 MinIO；然后：

1. 生成 CI 专用配置副本。
2. 用 `--network host` 启动 `aim-server:ci-<run>`，运行镜像默认 `mage start` 编排全部服务。
3. 轮询 `http://127.0.0.1:10002/`，接受 404 作为“监听成功”。
4. 等容器 Health 变为 `healthy`；`unhealthy` 或超时则输出日志并失败。
5. 收集 `container.log`、`container-inspect.json`、`image-inspect.json`。
6. 删除临时容器，只保留日志与镜像元数据。
7. `.dockerignore` 已增加 `_ci_output/`、`artifacts/`、`coverage.out`，避免把本地产物送入构建上下文。
8. 已按 Docker 输出路径 `_output/bin/platforms/linux/amd64` 本地验证构建脚本：13 个入口 + `_output/bin/tools/linux/amd64` 下 2 个辅助工具均生成。

CI 配置副本只修改临时副本：Redis 密码置空、静态服务发现关闭自动端口、关闭第二个监听。生产 `config/` 未被改。

## 5. 未完成验证

| 项目 | 状态 |
|---|---|
| `docker build` | 未执行 |
| amd64 镜像启动 | 未执行 |
| arm64 OCI 镜像 | 未执行 |
| 健康检查 | 未执行 |
| 容器日志 | 无 |
| 默认 `mage start` 全量编排 | 未本地验证；CI 运行时将启动全部服务 |
| 镜像漏洞扫描 | 未执行 |

## 6. 风险

1. `golang:1.27-alpine` 中 mage 与 `go mod download` 的兼容性需首跑确认。
2. 运行镜像复制了 `/go/pkg/mod`，镜像体积较大；若 mage 启动不依赖模块缓存，可后续瘦身。
3. `mage start` 依赖 `third_party` 与 `start-config.yml`；Runner 资源或全量启动超时需首跑确认。
4. 首次 buildx 多架构构建可能因 QEMU 速度或网络超时。

## 7. 后续验证入口

配置远程后，在 GitHub 手动运行 `AIM Server Build`，勾选 `build_docker=true`；下载 `aim-server-<sha>-docker` 与 `aim-server-<sha>-docker-arm64`，检查容器日志、inspect 与 OCI manifest。
