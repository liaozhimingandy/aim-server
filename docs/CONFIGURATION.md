# 配置说明

配置文件位于 `config/`，每个服务读取自己那一份 `aim-*.yml` 以及若干共享文件。所有服务均需 `-c <config 目录>`。

## 0. 配置优先级与加载流程

所有服务统一通过 `pkg/common/config.LoadConfig` 加载配置，优先级从低到高固定为：

```text
程序默认值（pkg/common/config/defaults.go）
        ↓ 被覆盖
config 文件（*.yml）
        ↓ 被覆盖
ENV 环境变量（最高）
```

- **程序默认值**：仅在 config 文件未配置且 ENV 未设置时使用，避免缺键导致零值。
- **config 文件**：保留现有 YAML 结构；镜像构建时把仓库根目录 `config/` 打包到 `/aim-server/config`，standalone Compose 不再挂载配置文件。
- **ENV 覆盖**：Go 加载器直接读取环境变量覆盖对应键（支持嵌套键、整数、布尔、字符串、列表）；同一配置项同时存在不带前缀的部署变量（如 `POSTGRES_HOST`）和旧前缀变量（如 `AIMENV_POSTGRES_HOST`）时，以不带前缀的部署变量优先。
- **空字符串/纯空白 = 未设置**：不会覆盖 config 文件，也不会把配置清空。
- **非法类型/缺失必填凭据/格式错误**：启动阶段直接失败并指出配置路径和对应 ENV 名称；不会静默使用错误配置。
- `deploy/standalone/entrypoint.sh` 只调用 `check-component -config-only` 校验配置并启动服务，**不再渲染或改写 config 文件**。

容器部署的目录结构、`.env.example`、常用 ENV 参考表与故障排查见 [`deploy/standalone/README.md`](../deploy/standalone/README.md)。

## 1. 文件清单

| 文件 | 作用 |
| --- | --- |
| `share.yml` | 全局密钥（`secret`）、RPC 注册名、多端/多登录策略 |
| `discovery.yml` | 服务发现（静态地址映射），**已切换为 static** |
| `aim-api.yml` | API 监听端口、Prometheus、限流 |
| `aim-msggateway.yml` | WS 端口、gRPC 端口、长连接参数 |
| `aim-msgtransfer.yml` | Kafka 消费并发、批处理参数 |
| `aim-push.yml` | 推送并发、离线推送 provider（默认 `enable: none`） |
| `aim-rtc.yml` | 通话 RTC / LiveKit 地址、API Key/Secret、房间与超时、Webhook 与对账参数 |
| `aim-crontask.yml` | 定时任务开关与周期 |
| `aim-rpc-*.yml` | 各 RPC 端口与业务开关 |
| `aim-rpc-qr.yml` | QR 邀请凭证 RPC（默认 gRPC 10340 / Prometheus 12340） |
| `kafka.yml` | Broker 地址、topic、消费组 |
| `redis.yml` | Redis 地址与连接池 |
| `postgres.yml` | PostgreSQL 19 连接串、库名、SSL、连接池、启动迁移开关 |
| `object-storage.yml` | bucket、凭证、内外网访问地址 |
| `log.yml` | 日志级别、输出、轮转 |
| `local-cache.yml` | 本地缓存容量与过期 |
| `notification.yml` / `webhooks.yml` | 通知模板与回调 |

## 2. 静态服务发现

```yaml
# config/discovery.yml
enable: static
static:
  services:
    auth: [ "127.0.0.1:10200" ]
    user: [ "127.0.0.1:10320" ]
    friend: [ "127.0.0.1:10240" ]
    group: [ "127.0.0.1:10260" ]
    conversation: [ "127.0.0.1:10220" ]
    msg: [ "127.0.0.1:10280" ]
    third: [ "127.0.0.1:10300" ]
    qr: [ "127.0.0.1:10340" ]
    push: [ "127.0.0.1:10170" ]
    messageGateway: [ "127.0.0.1:10140" ]
```

规则：

- 键名必须与代码内服务名一致，缺失任意一个会在启动时直接报错并列出缺失项。
- 同一服务配置多个地址时按列表顺序作为候选。
- 容器部署时把地址换成容器内可达地址（例如 `aim-rpc-user:10320`），不要把容器外地址写进容器内配置。

## 3. 关键参数

| 参数 | 位置 | 说明 |
| --- | --- | --- |
| `secret` | `share.yml` | API/注册接口的共享密钥，客户端注册与管理员 token 使用 |
| `kafka.address` | `kafka.yml` | Broker 地址；多分区部署时与 topic 分区数需匹配 |
| `kafka.toRedisGroupID` / `toPGGroupID` | `kafka.yml` | 消费组名，重置 offset 时须确认不影响其他项目 |
| `msgtransfer` 并发 | `aim-msgtransfer.yml` | 影响批处理吞吐与重复窗口 |
| `postgres.host` / `port` / `database` | `postgres.yml` | 隔离环境 `127.0.0.1:15432`，库名 `aim` |
| `objectStorage.publicRead` | `object-storage.yml` | `false` 时必须使用预签名 URL 下载 |
| `objectStorage.endpoint` / `publicEndpoint` | `object-storage.yml` | 分别为服务端访问与客户端访问地址，二者可不同 |
| `AIM_QR_BASE_URL` | 环境变量 | QR 邀请完整链接基础地址；为空返回 `/invite/{token}` |
| `AIM_QR_MAX_GROUP_MEMBERS` | 环境变量 | 二维码入群校验的群成员上限，默认 500 |
| `RTC_LIVEKITURL` / `RTC_LIVEKITAPIURL` 等 | 环境变量 | 通话 LiveKit 地址与凭据，详见第 7 节 |

## 4. 环境差异

- 默认模板端口（10002/10001/10200…）为上游默认值，多实例需要成组改端口并同步 `discovery.yml`。
- 隔离测试环境使用固定端口（10102/10101/10402–10408），见 `SERVICE_CATALOG.md`。
- 生产配置模板不在本仓库纳入范围；本仓库只保留可复现的本地/隔离配置样例。

## 5. 变更检查清单

修改端口或地址时必须同时核对：

1. 服务自身 `aim-*.yml`
2. `discovery.yml` 全部引用
3. `deploy/aim-rpc-consolidation/docker-compose.yml` 端口发布
4. 容器内健康检查脚本中的端口列表
5. 客户端连接地址（SDK 初始化参数）

## 6. PostgreSQL 环境变量覆盖

`postgres.yml` 中每个键都可被环境变量覆盖，优先级高于配置文件，且 yml 中缺失的键同样可以被注入。部署模板优先使用不带前缀的 `POSTGRES_*`；历史 `AIMENV_POSTGRES_*` 保持兼容，同名时 `POSTGRES_*` 优先：

| 键 | 环境变量（优先） | 兼容旧变量 | 说明 |
| --- | --- | --- | --- |
| `enable` | `POSTGRES_ENABLE` | `AIMENV_POSTGRES_ENABLE` | 是否启用 PG 存储 |
| `host` | `POSTGRES_HOST` | `AIMENV_POSTGRES_HOST` | 数据库地址 |
| `port` | `POSTGRES_PORT` | `AIMENV_POSTGRES_PORT` | 端口（PG 19 隔离环境为 `15432`） |
| `database` | `POSTGRES_DATABASE` | `AIMENV_POSTGRES_DATABASE` | 库名 |
| `username` | `POSTGRES_USERNAME` | `AIMENV_POSTGRES_USERNAME` | 用户 |
| `password` | `POSTGRES_PASSWORD` | `AIMENV_POSTGRES_PASSWORD` | 密码（必填，不得写死仓库） |
| `sslMode` | `POSTGRES_SSL_MODE` | `AIMENV_POSTGRES_SSL_MODE` | `disable` / `require` / `verify-full` |
| `sslRootCert` | `POSTGRES_SSL_ROOT_CERT` | `AIMENV_POSTGRES_SSL_ROOT_CERT` | 服务端 CA 路径 |
| `maxOpenConns` | `POSTGRES_MAX_OPEN_CONNS` | `AIMENV_POSTGRES_MAX_OPEN_CONNS` | 连接池上限 |
| `maxIdleConns` | `POSTGRES_MAX_IDLE_CONNS` | `AIMENV_POSTGRES_MAX_IDLE_CONNS` | 空闲连接数 |
| `connMaxLifeTime` | `POSTGRES_CONN_MAX_LIFE_TIME` | `AIMENV_POSTGRES_CONN_MAX_LIFE_TIME` | 连接最长存活（分钟） |
| `connMaxIdleTime` | `POSTGRES_CONN_MAX_IDLE_TIME` | `AIMENV_POSTGRES_CONN_MAX_IDLE_TIME` | 连接最长空闲（分钟） |
| `migrateOnStart` | `POSTGRES_MIGRATE_ON_START` | `AIMENV_POSTGRES_MIGRATE_ON_START` | 启动时自动执行迁移 SQL |

示例（空字符串不会覆盖 yml，要恢复 yml 值请取消设置变量或设为空）：

```bash
export POSTGRES_HOST=127.0.0.1
export POSTGRES_PORT=15432
export POSTGRES_PASSWORD='<从安全渠道注入>'
export POSTGRES_MAX_OPEN_CONNS=20
```

覆盖绑定在 `pkg/common/config/postgres_env.go`，加载与优先级逻辑在 `pkg/common/config/load_config.go`；回归测试见 `postgres_env_test.go` 与 `load_config_priority_test.go`。

其它共享配置同样支持部署变量覆盖：`LOG_LEVEL` / `LOG_JSON`（`log.yml`）、`REDIS_*`（`redis.yml`）、`KAFKA_*` 与 `KAFKA_TLS_*`（`kafka.yml`）、`S3_*`（`object-storage.yml`）、`SHARE_SECRET` / `IM_ADMIN_USER_ID` / `AIM_TEAM_USER_ID`（`share.yml`）、`AIM_CRON_*`（`aim-crontask.yml`）。完整列表以 `pkg/common/config/deploy_env.go` 与 `deploy/standalone/README.md` 为准。

## 7. RTC / LiveKit 环境变量

`aim-rtc.yml` 的环境变量前缀为 `RTC`（不是 `AIMENV_AIM_RTC`），连接地址和密钥禁止写死在配置文件里。环境变量优先级高于 `config/aim-rtc.yml`，由 Go 配置加载器在启动时直接覆盖对应字段；容器直接使用镜像内置 `/aim-server/config/aim-rtc.yml`，Compose 不挂载配置文件。

| 键 | 环境变量 | 说明 |
| --- | --- | --- |
| `enable` | `RTC_ENABLE` | 是否开启通话，默认 `true`；设为 `false` 时不校验 LiveKit 连接配置 |
| `livekitURL` | `RTC_LIVEKITURL` | 下发给客户端（浏览器/手机）的 LiveKit ws(s) 地址，如 `wss://livekit.example.com` |
| `livekitAPIURL` | `RTC_LIVEKITAPIURL` | 服务端访问 LiveKit RoomService 的 http(s) 地址，如 `http://host.docker.internal:7880`；留空时由 `livekitURL` 推导，容器内通常需要显式配置 |
| `livekitAPIKey` | `RTC_LIVEKITAPIKEY` | LiveKit API Key |
| `livekitAPISecret` | `RTC_LIVEKITAPISECRET` | LiveKit API Secret，只允许服务端持有 |

要求与提示：

- `RTC_ENABLE=true` 时 `RTC_LIVEKITURL`、`RTC_LIVEKITAPIKEY`、`RTC_LIVEKITAPISECRET` 任一为空，`aim-api` 启动阶段直接失败，错误信息会给出对应环境变量名。
- 旧变量名 `AIMENV_AIM_RTC_LIVEKITAPISECRET` 已废弃，需迁移为 `RTC_LIVEKITAPISECRET`。
- LiveKit Webhook 使用同一组 `RTC_LIVEKITAPIKEY` / `RTC_LIVEKITAPISECRET` 验签，必须与 LiveKit 服务端配置一致。
- 本地直接运行 `aim-api` 时示例：

```bash
export RTC_ENABLE=true
export RTC_LIVEKITURL=wss://livekit.example.com
export RTC_LIVEKITAPIURL=http://127.0.0.1:7880
export RTC_LIVEKITAPIKEY=your-key
export RTC_LIVEKITAPISECRET=your-secret
```

回归测试见 `pkg/common/config/load_config_test.go`、`pkg/common/cmd/rtc_config_test.go`。

## 8. 离线推送环境变量

`aim-push.yml` 默认 `enable: none`（不启用离线推送）。启用时可通过 `PUSH_*` 环境变量覆盖：

| 键 | 环境变量 | 说明 |
| --- | --- | --- |
| `enable` | `PUSH_ENABLE` | `none` / `getui` / `jpush` |
| `geTui.appKey` / `geTui.masterSecret` | `PUSH_GETUI_APPKEY` / `PUSH_GETUI_MASTERSECRET` | 启用 `getui` 时必填 |
| `geTui.intent` / `geTui.channelID` / `geTui.channelName` | `PUSH_GETUI_INTENT` / `PUSH_GETUI_CHANNELID` / `PUSH_GETUI_CHANNELNAME` | 个推 Android 通知配置（可选） |
| `jpush.appKey` / `jpush.masterSecret` | `PUSH_JPUSH_APPKEY` / `PUSH_JPUSH_MASTERSECRET` | 启用 `jpush` 时必填 |
| `jpush.pushURL` / `jpush.pushIntent` | `PUSH_JPUSH_PUSHURL` / `PUSH_JPUSH_PUSHINTENT` | JPush 推送地址与 Intent（可选） |

容器部署的完整变量样例见 `deploy/standalone/.env.example`。
