# AIM PostgreSQL 部署报告

## 1. 当前部署形态（隔离测试环境）

| 组件 | 现状 |
|---|---|
| PostgreSQL | 容器 `aim-pg19`，镜像 `postgres:19.0`（固定 tag，不用 latest），端口 `15432:5432`，数据卷 `aim-pg19-pgdata:/var/lib/postgresql`，健康检查 `pg_isready -U aim -d aim` |
| Redis | `yourim-p06-redis`（保留） |
| Kafka | `yourim-p06-kafka`（保留） |
| MinIO | `yourim-p06-minio`（保留） |
| MongoDB | `yourim-p06-mongo`（**仍运行**，消息/用户等仍依赖） |

PG18+ 镜像的数据目录约定变更：必须单挂载 `/var/lib/postgresql`，挂载 `/var/lib/postgresql/data` 会报 “PostgreSQL data in …” 并退出。首次启动踩到该问题，已按新约定重建容器。

## 2. 配置

`postgres.yml`（与其它配置文件同目录，服务通过 `-c <configDir>` 读取）：

```yaml
enable: true
host: 127.0.0.1
port: 15432
database: aim
username: aim
password: aim123
sslMode: disable
maxOpenConns: 10
maxIdleConns: 2
connMaxLifeTime: 30
connMaxIdleTime: 10
migrateOnStart: true
```

- `config.Postgres.DSN()` 生成 `postgres://user:pass@host:port/db?sslmode=...`，密码未硬编码在代码中，通过配置文件/环境变量注入。
- `pkg/common/cmd` 注册 `PostgresConfigFileName = "postgres.yml"`，对应环境变量前缀 `AAIMENV_POSTGRES`。
- 只有 rpc-msg 与 msgtransfer 读取该配置；其它服务保持 Mongo 配置不变，因此可用同一配置目录灰度。

## 3. 启动顺序与自检

1. PostgreSQL 健康（`pg_isready`）。
2. 服务 `pg.Open` 建池 → `Ping` → `current_setting('server_version')`。
3. 版本检查：不以 `19.` 开头直接返回错误并退出，禁止降级到 16/17/18。
4. `migrateOnStart=true` 时执行 Schema Migration（幂等）。
5. Redis / Kafka / MinIO 连接与迁移前一致。

实测启动日志：

```text
[store/stores.go:52] postgres storage enabled {"serverVersion": "19.0 (Debian 19.0-2.pgdg13+1)", "seqStore": "postgres", "idempotencyStore": "postgres"}
```

依赖不可用时的行为：PG 停机时发送返回明确 500 错误（含 dial 失败原因），进程不退出；PG 恢复后连接池自动重连。

## 4. docker-compose.yml 变更

新增 `postgres` 服务：

```yaml
postgres:
  image: "${POSTGRES_IMAGE:-postgres:19.0}"
  container_name: aim-postgres
  environment:
    - POSTGRES_USER=aim
    - POSTGRES_PASSWORD=${POSTGRES_PASSWORD:-aim123}
    - POSTGRES_DB=aim
  ports: ["15432:5432"]
  volumes:
    - "${DATA_DIR}/components/postgresql/data:/var/lib/postgresql"
  healthcheck:
    test: ["CMD-SHELL", "pg_isready -U aim -d aim"]
    interval: 5s
    retries: 10
```

Compose 语法已通过 `docker compose config --quiet`。

## 5. MongoDB 退出状态

**未退出**：

- `docker-compose.yml` 中 `mongodb` 服务仍在。
- 运行时仍有大量 mgo DAO 与 MongoDB Driver 依赖（`internal/rpc/*` 各自构造 mgo 客户端）。
- 未执行全项目搜索并删除依赖（因为消息、用户等尚未切换，删了会直接起不来）。
- 旧 MongoDB 数据与容器/卷按要求保留，未删除。

因此“AIM Server 运行时完全不依赖 MongoDB”这一验收项不满足。

## 6. 部署侧待办

1. 消息、用户等 DAO 全部切换后，删除 compose 中 `mongodb` 服务与健康检查。
2. 清理 `mongodb.yml`、`mongod` 初始化脚本、mgo 包与 mongo-driver 依赖。
3. 生产环境密码改为 Secret 注入，`postgres.yml` 不进仓库明文。
4. 增加 PG 连接池监控指标（当前只有 pgx 内部指标，未接 Prometheus）。
