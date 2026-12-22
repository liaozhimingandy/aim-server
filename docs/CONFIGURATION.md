# 配置说明

配置文件位于 `config/`，每个服务读取自己那一份 `aim-*.yml` 以及若干共享文件。所有服务均需 `-c <config 目录>`。

## 1. 文件清单

| 文件 | 作用 |
| --- | --- |
| `share.yml` | 全局密钥（`secret`）、RPC 注册名、多端/多登录策略 |
| `discovery.yml` | 服务发现（静态地址映射），**已切换为 static** |
| `aim-api.yml` | API 监听端口、Prometheus、限流 |
| `aim-msggateway.yml` | WS 端口、gRPC 端口、长连接参数 |
| `aim-msgtransfer.yml` | Kafka 消费并发、批处理参数 |
| `aim-push.yml` | 推送并发、离线推送 provider |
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
| `objectStorage.endpoint` / `externalAddress` | `object-storage.yml` | 分别为服务端访问与客户端访问地址，二者可不同 |
| `AIM_QR_BASE_URL` | 环境变量 | QR 邀请完整链接基础地址；为空返回 `/invite/{token}` |
| `AIM_QR_MAX_GROUP_MEMBERS` | 环境变量 | 二维码入群校验的群成员上限，默认 500 |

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

`postgres.yml` 中每个键都可被环境变量覆盖，变量名为 `AIMENV_POSTGRES_` + 键名的大写下划线形式，优先级高于配置文件，且 yml 中缺失的键同样可以被注入：

| 键 | 环境变量 | 说明 |
| --- | --- | --- |
| `enable` | `AIMENV_POSTGRES_ENABLE` | 是否启用 PG 存储 |
| `host` | `AIMENV_POSTGRES_HOST` | 数据库地址 |
| `port` | `AIMENV_POSTGRES_PORT` | 端口（PG 19 隔离环境为 `15432`） |
| `database` | `AIMENV_POSTGRES_DATABASE` | 库名 |
| `username` | `AIMENV_POSTGRES_USERNAME` | 用户 |
| `password` | `AIMENV_POSTGRES_PASSWORD` | 密码 |
| `sslMode` | `AIMENV_POSTGRES_SSL_MODE` | `disable` / `require` / `verify-full` |
| `maxOpenConns` | `AIMENV_POSTGRES_MAX_OPEN_CONNS` | 连接池上限 |
| `maxIdleConns` | `AIMENV_POSTGRES_MAX_IDLE_CONNS` | 空闲连接数 |
| `connMaxLifeTime` | `AIMENV_POSTGRES_CONN_MAX_LIFE_TIME` | 连接最长存活（分钟） |
| `connMaxIdleTime` | `AIMENV_POSTGRES_CONN_MAX_IDLE_TIME` | 连接最长空闲（分钟） |
| `migrateOnStart` | `AIMENV_POSTGRES_MIGRATE_ON_START` | 启动时自动执行迁移 SQL |

示例：

```bash
export AIMENV_POSTGRES_HOST=127.0.0.1
export AIMENV_POSTGRES_PORT=15432
export AIMENV_POSTGRES_MAX_OPEN_CONNS=20
```

覆盖逻辑在 `pkg/common/config/postgres_env.go` 中显式绑定，回归测试见 `postgres_env_test.go`。
