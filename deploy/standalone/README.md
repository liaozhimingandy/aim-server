# AIM Server Docker Compose 单服务部署

本目录只部署 AIM Server 单容器。PostgreSQL 19、Redis、Kafka、RustFS / S3 对象存储由外部提供，默认按宿主机可达地址 `host.docker.internal` 配置；如依赖在其他机器，请改为对应内网/公网可达地址。

## 1. 配置来源与优先级

镜像构建时会把仓库根目录 `config/` 打进镜像的 `/aim-server/config`，**Compose 不再挂载配置文件**。运行时配置优先级固定为：

```text
ENV 环境变量（最高）
        ↓ 覆盖
镜像内置 config/*.yml（/aim-server/config，来自仓库根目录 config/）
        ↓ 覆盖
程序默认值（pkg/common/config/defaults.go，最低）
```

关键约定：

1. **Compose 只声明必须填写的变量**：未在 `.env` 或 Shell 中提供时，`docker compose` 直接报错，不会带着空值启动。
2. **其他配置使用镜像内置 `config/*.yml` 默认值**；需要覆盖时，把对应的可选 ENV 写入 `.env`，Compose 的 `env_file` 会把 `.env` 的所有键传入容器。
3. **ENV 为空字符串或纯空白 = 未设置**：不覆盖镜像内置 config。
4. 完整的环境变量清单（含所有可覆盖配置、默认值、兼容旧变量）见文档库：
   `https://github.com/liaozhimingandy/docs-aim/blob/main/docs/deployment/environment-variables.md`
5. `entrypoint.sh` 只校验并启动服务，不渲染、不改写 `/aim-server/config` 下的 YAML。

## 2. 目录结构

```text
deploy/standalone/
├── docker-compose.yml       # 只声明必填 ENV、镜像、日志卷、健康检查
├── .env.example             # 必填变量示例 + 可选覆盖注释
├── entrypoint.sh            # 校验内置 config 并启动服务
└── README.md
```

默认配置文件在仓库根目录 `config/`（不是本目录）；构建镜像时由 Dockerfile 复制到 `/aim-server/config`。

## 3. 快速启动

前提：外部 PostgreSQL 19、Redis、Kafka、RustFS / S3 已就绪，且对象存储 bucket（默认 `aim`）已创建。

```bash
cd deploy/standalone
cp .env.example .env
# 编辑 .env：替换所有 change-me-* 占位值，并确认依赖地址可达
docker compose up -d
docker compose ps
docker compose logs -f aim-server
```

说明：

- 如镜像不在当前环境，请先在仓库根目录构建并推送/加载镜像，然后修改 `.env` 的 `AIM_SERVER_IMAGE`，或修改 Compose 默认镜像。
- 容器默认不向宿主机发布 10001/10002 端口，唯一对外入口应是对外 Nginx（HTTPS + Host 分流）；本机排查可在容器内执行 `wget -qO- http://127.0.0.1:10002/healthz`。
- 启动入口会先执行 `check-component -config-only`，配置解析失败、必填凭据缺失、ENV 类型非法会立即退出并打印原因。
- 仅查看最终生效配置（不连接外部依赖）：

```bash
cd deploy/standalone
docker compose run --rm -e AIM_CONFIG_ONLY=1 aim-server
```

输出中密码/密钥只显示 `set` 或 `empty`，不会打印明文。

## 4. 必填配置（留在 docker-compose.yml）

以下变量在 `docker-compose.yml` 的 `environment` 中，通过 `${VAR:?...}` 做 Compose 级校验：

| 变量 | 说明 | 镜像内置默认 |
| --- | --- | --- |
| `POSTGRES_HOST` | PostgreSQL 主机 | `127.0.0.1`（容器内不可用） |
| `POSTGRES_PORT` | PostgreSQL 端口 | `5432` |
| `POSTGRES_PASSWORD` | PostgreSQL 密码 | `aim123`（不安全，仅本地开发） |
| `REDIS_ADDRESS` | Redis 地址 `host:port` | `localhost:16379`（容器内不可用） |
| `REDIS_PASSWORD` | Redis 密码 | `aim123`（不安全，仅本地开发） |
| `KAFKA_ADDRESS` | Kafka 地址 | `localhost:19094`（容器内不可用） |
| `S3_ENDPOINT` | 服务端访问对象存储地址 | `http://localhost:10005`（容器内不可用） |
| `S3_PUBLIC_ENDPOINT` | 客户端访问预签名 URL 的地址 | `http://localhost:10005`（客户端不可达） |
| `S3_ACCESS_KEY` | 对象存储 Access Key | `root`（不安全） |
| `S3_SECRET_KEY` | 对象存储 Secret Key | 空（启动校验失败） |
| `SHARE_SECRET` | 共享签名密钥 | `aim123`（不安全） |

RTC / LiveKit：

- 镜像内置 `config/aim-rtc.yml` 默认 `enable: true`，因此默认需要 `RTC_LIVEKITURL`、`RTC_LIVEKITAPIKEY`、`RTC_LIVEKITAPISECRET`（在 Compose 中列出，启动时由应用校验）。
- 若关闭通话：在 `.env` 中设置 `RTC_ENABLE=false`，以上三项可留空。

其他配置（数据库名、用户名、连接池、Kafka topic/group、S3 region/bucket、日志级别、Cron、Push 等）默认使用镜像内 `config/*.yml` 的值；需要修改时在 `.env` 中写对应 ENV 即可。

## 5. 修改默认配置

镜像内置配置来自仓库根目录 `config/`。修改默认配置需要改仓库里的 `config/*.yml`，重新构建并推送镜像，然后更新 `AIM_SERVER_IMAGE` 并重启容器。**不要**再向 `deploy/standalone/` 添加 `config/` 挂载，也不要在运行时改容器内 `/aim-server/config`。

如果只是部署环境差异（地址、密码、日志级别、S3 bucket 等），优先通过 `.env` 的 ENV 覆盖，无需重建镜像。

日志：镜像内置 `config/log.yml` 的 `storageLocation` 为 `../../../../logs/`，服务以 `/aim-server/_output/bin/platforms/linux/amd64` 为工作目录，解析为 `/aim-server/_output/logs`，Compose 将宿主机 `./logs` 挂载到该目录。

## 6. 使用 ENV 覆盖配置

### 方式 A：写入 `.env`（推荐，适用于所有已支持的 ENV）

```dotenv
LOG_LEVEL=6
AIM_ENV=prod
AIM_OBJECT_URL_PREFIX=https://files.example.com
POSTGRES_DATABASE=aim
S3_BUCKET=aim
```

`.env` 中所有键都会经 `env_file` 传入容器；空字符串等于未设置，不会覆盖内置 config。必填变量在 `.env` 中同时参与 Compose 插值校验。

### 方式 B：临时覆盖必填变量（Shell 环境变量）

```bash
cd deploy/standalone
POSTGRES_HOST=10.0.0.10 docker compose up -d
```

Shell 环境变量对 `docker-compose.yml` 中声明的必填变量生效，并优先于 `.env` 中的同名值。可选变量若不在 Compose 中声明，Shell 直接 `export` 不会自动进入容器，请写入 `.env` 或使用 `docker compose run -e LOG_LEVEL=6 ...`。

### 方式 C：一次性排查时传 ENV

```bash
docker compose run --rm -e LOG_LEVEL=6 -e AIM_CONFIG_ONLY=1 aim-server
```

注意：空字符串仍按“未设置”处理，不会清空内置 config。

## 7. 故障排查

| 现象 | 排查方式 |
| --- | --- |
| `docker compose config` 报 `... 必填` | 在 `.env` 或 Shell 中设置对应必填变量；参考 `.env.example` |
| 提示配置文件不存在/不可读 | 镜像未包含最新 `config/`；检查 Dockerfile 构建上下文，或重新构建镜像。当前部署不再挂载 `./config` |
| YAML 格式错误 | 运行 `docker compose run --rm -e AIM_CONFIG_ONLY=1 aim-server`，错误会带文件名与解析位置；修改仓库 `config/*.yml` 后重建镜像 |
| ENV 没有生效 | 确认变量名拼写正确（见文档库清单），并确认它写在 `.env` 中；用 `AIM_CONFIG_ONLY=1` 查看生效配置。注意空字符串等于未设置 |
| ENV 覆盖了配置文件 | 检查 `.env` 或 Shell 中是否设置了同名变量；ENV 优先级高于内置 config |
| 服务无法连接 PostgreSQL | 确认容器内 `host.docker.internal` 是否可达；检查 `POSTGRES_HOST/PORT/DATABASE/USERNAME/PASSWORD`、SSL 模式；`docker compose logs aim-server` 会显示 `check-component` 结果 |
| 服务无法连接 Redis | 确认 `REDIS_ADDRESS` 为容器内可达的 `host:port`、`REDIS_PASSWORD`/DB 正确 |
| Kafka 连接失败 | 确认 `KAFKA_ADDRESS` 可解析可达；启用 TLS/认证时核对 `KAFKA_USERNAME/PASSWORD` 与 `KAFKA_TLS_*` |
| RustFS / S3 连接失败 | 确认 `S3_ENDPOINT` 容器内可达、bucket 已创建、`S3_ACCESS_KEY/S3_SECRET_KEY` 有效；需要虚拟主机风格时调整 `forcePathStyle` |
| 容器运行但 AIM Server 未启动/一直不健康 | 查看 `docker compose logs aim-server`；入口先跑 `check-component -config-only`，再启动各进程；配置错误会退出容器，进程异常看 `docker compose ps` 与 `/healthz` |
| 容器启动即退出，提示 `set ...` | 按错误信息设置对应 ENV（写入 `.env`），不要使用示例占位值 |

## 8. 停止与重建

```bash
docker compose stop          # 优雅停止
docker compose up -d         # 启动
docker compose down          # 删除容器（不会删除外部数据库/Redis/Kafka/RustFS 数据）
```

本目录不创建也不删除外部基础设施的数据卷和数据库数据；历史兼容变量 `AIMENV_*` 仍可用，但同名配置优先使用推荐的不带前缀部署变量。
