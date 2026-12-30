# AIM Server 部署文档

本文档用于从零部署 AIM Server（`aim-server`，分支 `feature/postgresql-19-migration`）。存储层已彻底移除 MongoDB，唯一持久化数据库为 **PostgreSQL 19**，消息经 Kafka 异步落库，Redis 承担长连接状态、Seq、缓存与会话索引，RustFS 承担对象存储。

## 1. 组件与端口

| 组件 | 二进制 | 默认端口 | 端口来源 |
| --- | --- | --- | --- |
| HTTP API | `aim-api` | 10002 | `aim-api.yml` |
| 长连接网关 | `aim-msggateway` | WS 10001 / gRPC 10140 | `aim-msggateway.yml` |
| 消息转储 | `aim-msgtransfer` | 12020（Prometheus） | `aim-msgtransfer.yml` |
| 推送 | `aim-push` | 10170 | `aim-push.yml` |
| 认证 RPC | `aim-rpc-auth` | 10200 | `aim-rpc-auth.yml` |
| 会话 RPC | `aim-rpc-conversation` | 10220 | `aim-rpc-conversation.yml` |
| 关系 RPC | `aim-rpc-friend` | 10240 | `aim-rpc-friend.yml` |
| 群组 RPC | `aim-rpc-group` | 10260 | `aim-rpc-group.yml` |
| 消息 RPC | `aim-rpc-msg` | 10280 | `aim-rpc-msg.yml` |
| 第三方 RPC | `aim-rpc-third` | 10300 | `aim-rpc-third.yml` |
| QR 邀请 RPC | `aim-rpc-qr` | 10340 | `aim-rpc-qr.yml` |
| 用户 RPC | `aim-rpc-user` | 10320 | `aim-rpc-user.yml` |
| 定时任务 | `aim-crontask` | 无常驻端口 | `aim-crontask.yml` |

外部依赖：

| 依赖 | 版本要求 | 说明 |
| --- | --- | --- |
| PostgreSQL | **19.x（强制）** | 启动自检 `server_version` 不以 `19.` 开头直接失败退出 |
| Redis | 6/7 | 需支持 `SETNX`、`HINCRBY`、`LPUSH` 等基础命令；不支持 Redis Cluster 模式配置项 |
| Kafka | 3.x | `toRedis` / `toPush` / `toPG` 三个 topic 与消费组 |
| RustFS / S3 | 兼容 S3 v4 签名 | bucket 建议私有读，下载走预签名 URL |

## 2. 构建

```bash
# 环境（Windows 开发机示例，Linux 去掉 -p 1 亦可）
export GOTOOLCHAIN=local GOFLAGS=-mod=mod GOPROXY=off GOSUMDB=off CGO_ENABLED=0
go build -p 1 ./...                       # 全量编译校验
go vet ./...                              # 静态检查，必须为 0 告警

go build -p 1 -o bin/aim-api         ./cmd/aim-api
go build -p 1 -o bin/aim-msggateway  ./cmd/aim-msggateway
go build -p 1 -o bin/aim-msgtransfer ./cmd/aim-msgtransfer
go build -p 1 -o bin/aim-push        ./cmd/aim-push
go build -p 1 -o bin/aim-crontask     ./cmd/aim-crontask
for s in auth user friend group conversation msg third qr; do
  go build -p 1 -o "bin/aim-rpc-$s" "./cmd/aim-rpc/aim-rpc-$s"
done
```

**构建注意事项**

- 链接 `aim-msggateway` 的峰值内存较高，`-p 4` 在 16GB 内存的 Windows 机器上会触发 `VirtualAlloc errno=1455 / out of memory`，必须用 `-p 1` 串行构建。
- 构建产物为静态链接可执行文件（`CGO_ENABLED=0`），无 glibc 版本约束。
- 禁止提交 `bin/` 目录，构建产物由 CI 或部署机自行生成。

## 3. 配置

配置文件目录通过 `-c <config 目录>` 传入，每个服务读取自己的 `aim-*.yml` 与共享文件。完整键说明见 `docs/CONFIGURATION.md`，此处只列部署必改项。

统一配置优先级：**程序默认值 < config 文件 < ENV 环境变量**。ENV 为空字符串或纯空白时视为未设置，保留 config 文件值；加载入口为 `pkg/common/config/load_config.go`，所有服务一致。镜像构建时会把仓库根目录 `config/` 打包进 `/aim-server/config`；standalone Compose 不再挂载配置文件，只保留必填 ENV，并在启动时校验配置后直接使用镜像内置 config。

用户通常只需在 `deploy/standalone/.env` 配置镜像、外部依赖地址和必填凭据；端口、连接池、topic、日志格式等默认值放在 `config/*.yml`，需要时用 ENV 覆盖对应项即可：

```bash
LOG_LEVEL=6 POSTGRES_HOST=10.0.0.10 docker compose up -d
```

| 文件 | 必改项 |
| --- | --- |
| `share.yml` | `secret`（通过 `SHARE_SECRET` 注入）、`imAdminUserID` |
| `discovery.yml` | `enable: static` 与 `static.services` 全部地址（键名与 `RpcRegisterName` 一致） |
| `postgres.yml` | `host` / `port` / `database` / `username` / `password`（密码通过 `POSTGRES_PASSWORD` 注入） |
| `redis.yml` | 地址、密码、DB 号 |
| `kafka.yml` | `address`、三个 topic 与消费组名 |
| `object-storage.yml` | `endpoint`、`accessKeyID`、`secretAccessKey`、`bucket`、`publicRead`、`publicEndpoint`（凭据通过 `S3_ACCESS_KEY` / `S3_SECRET_KEY` 注入） |
| `log.yml` | `storageLocation`（日志目录），生产建议 JSON 格式 + 按天轮转 |
| `aim-api.yml` | 监听端口、Logto 认证参数、压缩级别 |
| `aim-rtc.yml` | LiveKit 连接地址与密钥（推荐通过 `RTC_*` 环境变量注入，见下文） |
| `aim-msggateway.yml` | `longConnSvr.ports`（WS）、`rpc.ports`（gRPC）、最大连接数与包长 |

### PostgreSQL 环境变量覆盖

`postgres.yml` 的所有键都可被环境变量覆盖，优先级高于配置文件，可注入 yml 中不存在的键。部署模板优先使用不带前缀的 `POSTGRES_*`，旧的 `AIMENV_POSTGRES_*` 继续兼容，同名时 `POSTGRES_*` 优先：

| 键 | 环境变量（优先） | 兼容旧变量 |
| --- | --- | --- |
| `enable` | `POSTGRES_ENABLE` | `AIMENV_POSTGRES_ENABLE` |
| `host` | `POSTGRES_HOST` | `AIMENV_POSTGRES_HOST` |
| `port` | `POSTGRES_PORT` | `AIMENV_POSTGRES_PORT` |
| `database` | `POSTGRES_DATABASE` | `AIMENV_POSTGRES_DATABASE` |
| `username` | `POSTGRES_USERNAME` | `AIMENV_POSTGRES_USERNAME` |
| `password` | `POSTGRES_PASSWORD` | `AIMENV_POSTGRES_PASSWORD` |
| `sslMode` | `POSTGRES_SSL_MODE` | `AIMENV_POSTGRES_SSL_MODE` |
| `maxOpenConns` | `POSTGRES_MAX_OPEN_CONNS` | `AIMENV_POSTGRES_MAX_OPEN_CONNS` |
| `maxIdleConns` | `POSTGRES_MAX_IDLE_CONNS` | `AIMENV_POSTGRES_MAX_IDLE_CONNS` |
| `connMaxLifeTime` | `POSTGRES_CONN_MAX_LIFE_TIME`（分钟） | `AIMENV_POSTGRES_CONN_MAX_LIFE_TIME` |
| `connMaxIdleTime` | `POSTGRES_CONN_MAX_IDLE_TIME`（分钟） | `AIMENV_POSTGRES_CONN_MAX_IDLE_TIME` |
| `migrateOnStart` | `POSTGRES_MIGRATE_ON_START` | `AIMENV_POSTGRES_MIGRATE_ON_START` |

连接池参数在 `pg.Open` 中真实生效（`MaxConnLifetime` / `MaxConnIdleTime` 均转换为 pgx 配置），不再是"配置了但没使用"的装饰项。

### Redis / Kafka / 对象存储 / 其它部署变量

| 文件 | 主要 ENV 覆盖项 |
| --- | --- |
| `redis.yml` | `REDIS_ADDRESS`、`REDIS_USERNAME`、`REDIS_PASSWORD`、`REDIS_MODE`、`REDIS_DB`、`REDIS_MAX_RETRY`、`REDIS_POOL_SIZE` |
| `kafka.yml` | `KAFKA_ADDRESS`、`KAFKA_USERNAME`、`KAFKA_PASSWORD`、`KAFKA_COMPRESS_TYPE`、`KAFKA_TO_*_TOPIC`、`KAFKA_TO_*_GROUP_ID`、`KAFKA_TLS_ENABLE` 等 |
| `object-storage.yml` | `S3_ENDPOINT`、`S3_PUBLIC_ENDPOINT`、`S3_REGION`、`S3_BUCKET`、`S3_ACCESS_KEY`、`S3_SECRET_KEY`、`S3_FORCE_PATH_STYLE`、`S3_PUBLIC_READ` |
| `log.yml` | `LOG_LEVEL`（6 调试 / 3 生产）、`LOG_JSON`、`LOG_STDOUT`、`LOG_STORAGE_LOCATION` |
| `share.yml` | `SHARE_SECRET`、`IM_ADMIN_USER_ID`、`AIM_TEAM_USER_ID` |
| `aim-crontask.yml` | `AIM_CRON_EXECUTE_TIME`、`AIM_CRON_RETAIN_CHAT_RECORDS`、`AIM_CRON_FILE_EXPIRE_TIME`、`AIM_CRON_SDKLOG_EXPIRE_TIME`、`AIM_CRON_DELETE_OBJECT_TYPES`、`AIM_CRON_SDKLOG_OBJECT_TYPES` |

启动阶段会校验必填凭据、端口/地址格式、URL scheme 与数值范围；缺失或仍为占位值时直接失败并指出对应 ENV 名称。

### RTC / LiveKit 环境变量覆盖

`aim-rtc.yml` 的环境变量前缀为 `RTC`，连接地址和凭据必须按部署环境注入，不能写死在镜像或仓库配置中。旧名 `AIMENV_AIM_RTC_LIVEKITAPISECRET` 已废弃。

| 键 | 环境变量 | 说明 |
| --- | --- | --- |
| `enable` | `RTC_ENABLE` | 是否开启通话，默认 `true` |
| `livekitURL` | `RTC_LIVEKITURL` | 客户端连接的 LiveKit ws(s) 地址，如 `wss://livekit.example.com` |
| `livekitAPIURL` | `RTC_LIVEKITAPIURL` | 服务端访问 LiveKit RoomService 的 http(s) 地址；留空由 `livekitURL` 推导，容器部署建议显式配置 |
| `livekitAPIKey` | `RTC_LIVEKITAPIKEY` | LiveKit API Key |
| `livekitAPISecret` | `RTC_LIVEKITAPISECRET` | LiveKit API Secret，仅服务端持有 |

`RTC_ENABLE=true` 时缺少 `RTC_LIVEKITURL` / `RTC_LIVEKITAPIKEY` / `RTC_LIVEKITAPISECRET` 任一变量，`aim-api` 会在启动阶段直接失败并提示变量名。单服务容器部署的完整环境变量见 `deploy/standalone/.env.example` 与 `deploy/standalone/README.md`。

离线推送 `aim-push.yml` 默认 `enable: none`，可通过 `PUSH_ENABLE`（`none` / `getui` / `jpush`）及对应厂商凭据启用，详见 `docs/CONFIGURATION.md` 第 8 节。

## 4. 部署方式 A：单机进程（当前已验证形态）

启动顺序：基础设施 → RPC → 推送/转储 → API/网关。

```bash
# 1) 基础设施（示例：容器）
docker run -d --name aim-pg19 -e POSTGRES_USER=aim -e POSTGRES_PASSWORD='replace-with-strong-password' \
  -e POSTGRES_DB=aim -p 15432:5432 postgres:19
docker run -d --name aim-redis -p 6379:6379 redis:7
# Kafka / RustFS 按团队镜像部署，端口与 kafka.yml、object-storage.yml 保持一致

# 2) 启动服务（无依赖顺序要求，但 RPC 先起可减少首请求失败）
./bin/aim-rpc-auth        -c ./config &
./bin/aim-rpc-user        -c ./config &
./bin/aim-rpc-friend      -c ./config &
./bin/aim-rpc-group       -c ./config &
./bin/aim-rpc-conversation -c ./config &
./bin/aim-rpc-msg         -c ./config &
./bin/aim-rpc-third       -c ./config &
./bin/aim-rpc-qr          -c ./config &
./bin/aim-push            -c ./config &
./bin/aim-msgtransfer     -c ./config &
./bin/aim-api             -c ./config &
./bin/aim-msggateway      -c ./config &
# 多实例：追加 -i 1（端口按配置数组第 2 项自动偏移）
```

Windows 开发机可用仓库外的 `aim-work/start-aim.ps1`（`Start-Process` + 输出重定向到 `logs/`）。

### systemd 单元参考

```ini
[Unit]
Description=AIM API
After=network-online.target

[Service]
WorkingDirectory=/opt/aim
ExecStart=/opt/aim/bin/aim-api -c /opt/aim/config
Restart=always
RestartSec=3
LimitNOFILE=65535
Environment=AIMENV_POSTGRES_HOST=10.0.0.10

[Install]
WantedBy=multi-user.target
```

`aim-msggateway` 需要额外提高 `LimitNOFILE`（建议 65535 以上），其 WS 最大连接数由 `websocketMaxConnNum` 限制。

## 5. 部署方式 B：容器/Kubernetes

`deployments/` 下保留了上游 Helm charts 与 K8s manifest，**其资源名与镜像名仍沿用 `aim-*` 历史命名**（重命名会牵动 chart、service、Ingress 与监控规则，需单独迁移）。使用前必须修改：

1. `deployments/deploy/aim-config.yml`：替换为 AIM 的 `postgres.yml` / `discovery.yml` 静态映射；
2. 各 `*-deployment.yml` 的镜像地址与启动参数（`-c /config`）；
3. 移除任何 `mongo` 相关 Service/Secret，确认无残留 `MONGO_*` 环境变量；
4. `aim-msggateway-deployment.yml` 的 Service `targetPort` 同时暴露 WS 与 gRPC 两个端口。

最小 docker compose 结构（可直接作为私有部署起点）：

```yaml
services:
  aim-api:
    image: aim/aim-server:latest
    command: ["/app/aim-api", "-c", "/config"]
    ports: ["10002:10002"]
    volumes: ["./config:/config:ro"]
    environment:
      AIMENV_POSTGRES_HOST: postgres
      AIMENV_POSTGRES_PORT: "5432"
  # aim-msggateway / aim-rpc-* / aim-push / aim-msgtransfer 同构，
  # 仅 command 与 ports 不同，配置目录共享同一份 volume。
```

容器内 `discovery.yml` 必须写容器网络内可达地址（如 `aim-rpc-user:10320`），写宿主机 `127.0.0.1` 会导致 RPC 调用全部失败。

完整单容器编排请直接使用 `deploy/standalone/docker-compose.yml`：它不挂载任何 config，直接使用镜像内置 `/aim-server/config`（构建时来自仓库根 `config/`）；Compose 只声明必填 ENV，其他可选覆盖项通过 `.env`（`env_file`）传入，入口只校验并启动，不再渲染 YAML。上面的最小片段仅用于说明单服务二进制如何挂载配置；生产不要照搬把 10002 直接发布到公网。

## 6. 首次启动与数据库迁移

- 迁移脚本位于 `pkg/common/storage/database/pg/migrations/`，通过 `go:embed` 打包进二进制。
- `migrateOnStart: true` 时，服务启动会按文件名顺序执行未应用的迁移；`false` 时完全跳过（适合由独立发布流程执行迁移）。
- 迁移执行受 **PostgreSQL 会话级咨询锁** 保护（键 `0x41494D5F4D4947`），多实例同时启动不会并发改表。
- 已应用迁移记录在 `schema_migrations(version, checksum, duration_ms)`；**已应用的 SQL 文件禁止修改**，checksum 不一致会直接拒绝启动并报 `migration ... checksum changed`。新增变更请追加 `0005_*.sql`。
- 当前迁移清单：

| 版本 | 内容 |
| --- | --- |
| `0001_init.sql` | 基础表（users/friends/groups/messages/conversations/objects/logs 等） |
| `0002_message_revoke.sql` | 消息撤回相关字段与 `user_commands` |
| `0003_request_unique.sql` | 好友/群申请唯一约束 |
| `0004_cleanup_redundant.sql` | 删除重复索引 `messages_conv_seq_idx` 与三张无引用表 |

## 7. 验收

```bash
# 1) 进程与端口
ss -lntp | grep -E '10001|10002|10140|10170|10200|10220|10240|10260|10280|10300|10320|10340|12340'

# 2) 数据库自检
psql "postgres://aim:<POSTGRES_PASSWORD>@127.0.0.1:15432/aim?sslmode=disable" \
  -c "select current_setting('server_version')" \
  -c "select version from schema_migrations order by version"

# 3) 管理员 token + 发一条消息（API 侧最小闭环，secret 请用 SHARE_SECRET 或 share.yml 中的真实值替换）
curl -s -X POST http://127.0.0.1:10002/auth/get_admin_token \
  -H 'Content-Type: application/json' \
  -d '{"secret":"<SHARE_SECRET>","userID":"imAdmin"}'
```

隔离环境已配套端到端脚本（`p06-harness`），11 个阶段覆盖 WS 登录、单聊收发、投递幂等、重复消息、离线拉取、媒体上传下载、群聊 fanout、多端、已读、断线重连。验收标准：全部 `FAIL/ERROR = 0`，且 `messages` 表行数等于 `distinct server_msg_id` 行数、`msg_idempotency` 中 `status='PERSISTED'` 比例 100%。

## 8. 升级与回滚

1. 备份：`pg_dump -Fc -f aim_$(date +%F).dump aim`，同时导出 `schema_migrations`。
2. 停机窗口内停 `aim-msgtransfer` → `aim-push` → `aim-msggateway`/`aim-api` → RPC，避免升级期间消息转储与推送错位。
3. 替换二进制，启动首个实例观察迁移日志；确认 `schema_migrations` 新版本行写入成功后再启动其余实例。
4. 回滚：回滚二进制即可（迁移均为向后兼容的加表/加列与清理），**不要**手工删 `schema_migrations` 行；如迁移引发问题，需按对应版本的逆操作脚本人工评估后执行。

## 9. 安全基线

- `share.yml#secret` 与 `postgres.yml#password` 必须通过环境变量或 Secret 注入，禁止入库。
- 生产必须 `sslMode: require` 或 `verify-full`。
- `objectStorage.publicRead: false`，客户端只拿预签名 URL；桶策略禁止匿名 List。
- API 仅暴露 `/auth/get_admin_token` 与 `/auth/parse_token` 免 token，其余接口强制 `token` 头。
- 网关握手参数（`token`/`sendID`/`platformID`）来自 URL query，前置代理需记录并限制来源，避免日志泄漏 token。

## 10. 已知限制

- Redis 不支持 Cluster 模式（配置项已移除），横向扩展依赖代理或分库。
- `aim-crontask` 依赖少量历史任务，当前默认未常驻；启用前需确认 `aim-crontask.yml` 的周期与数据库压力。
- `deployments/` 内模板仍用上游命名，与 `aim-*` 二进制名不一致，容器化迁移时需逐一核对。
- WebSocket 消息体上限默认 4KB（`websocketMaxMsgLen`），大对象必须走对象存储 + 消息体只带 URL。
