# AIM Server 集成测试报告

## 1. 结论

新增了真实 Redis、Kafka、MinIO 集成测试代码，并保留了 PostgreSQL 19 测试。**本机未执行真实集成测试**，因为本机没有对应服务，且 Docker 引擎不可用；GitHub Actions 中也尚未运行。本地 `go test ./test/integration` 只证明测试代码可编译，所有用例因缺少环境变量而 `skip`，不能计为通过。

## 2. 测试矩阵

| 服务 | 测试 | 环境变量 | 覆盖内容 | 未覆盖 |
|---|---|---|---|---|
| PostgreSQL 19 | `pg_integration_test.go` | `AIM_PG_DSN` | 打开连接、强制 19.x、Migration 幂等、Seq Malloc/MaxSeq 只增、持久化 seq 防线、幂等状态机、消息批量写/重放/唯一约束/游标分页 | 多节点并发、复制、故障切换 |
| Redis | `TestRedisRealIntegration` | `AIM_REDIS_ADDR`、`AIM_REDIS_PASSWORD` | Ping、Set/Get、Lua SET、Lua INCR 序列、关闭重连后读回 | 集群、哨兵、宕机恢复、真实缓存业务路径 |
| Kafka | `TestKafkaRealIntegration` | `AIM_KAFKA_ADDR` | CreateTopic、SyncProducer、ConsumerGroup 分配、消息消费、MarkMessage + Commit、删除 Topic | 已提交 Offset 回读断言、broker 故障、重试恢复、多分区 |
| MinIO | `TestMinIORealIntegration` | `AIM_MINIO_ENDPOINT`、`AIM_MINIO_ACCESS_KEY`、`AIM_MINIO_SECRET_KEY` | MakeBucket、PutObject、GetObject 逐字节比对、StatObject、RemoveObject、RemoveBucket | 分片上传、预签名 URL、权限策略 |

## 3. CI 服务容器

| 服务 | 镜像 | 端口 | 健康检查 |
|---|---|---|---|
| PostgreSQL | `postgres:19.0` | 5432 | `pg_isready` |
| Redis | `redis:7.0.0` | 16379→6379 | `redis-cli ping` |
| Kafka | `apache/kafka:3.9.1` | 19094→9092 | `kafka-broker-api-versions.sh` |
| MinIO | `minio/minio:RELEASE.2024-01-11T07-46-16Z` | 10005→9000 | 独立 `docker run ... server /data`，CI 轮询 `/minio/health/live` |

PostgreSQL 19.0 已于 2026-11-19 正式发布，Docker 官方标签 `19.0` 可用。CI 明确固定 `postgres:19.0`，不使用 `latest`，不回退 16/17/18。

## 4. 本地结果

- `go vet ./test/integration`：通过。
- `go test ./test/integration`：通过，但因环境变量缺失全部 skip。
- 未启动 PostgreSQL/Redis/Kafka/MinIO。
- 未执行 Docker 服务容器。

## 5. 云端预期执行方式

每个集成测试是独立 job，启动对应 service container，设置环境变量后执行单个测试：

```bash
go test -count=1 -v ./pkg/common/storage/database/pg
go test -count=1 -v ./test/integration -run TestRedisRealIntegration
go test -count=1 -v ./test/integration -run TestKafkaRealIntegration
go test -count=1 -v ./test/integration -run TestMinIORealIntegration
```

服务容器随 job 结束销毁，不保留 CI 临时数据库。

## 6. 已知缺口

1. Kafka 的 `Commit()` 调用未被回读验证；需要通过 admin 查询 consumer group offset 才能确认提交落盘。
2. Kafka 未做 broker 故障注入、重试和恢复测试。
3. Redis 重连只覆盖客户端主动关闭后重连，不是服务端宕机恢复。
4. PostgreSQL 测试为单连接池，不覆盖并发争抢同一会话 Seq。
5. MinIO 未覆盖大文件分片、断点续传和权限边界。
6. 所有结果均为本地“未执行”，云端真实结果待远程仓库接入后产生。

## 7. 结论级别

- 测试代码：已落地。
- 本地编译：通过。
- 本地真实集成：未执行。
- 云端真实集成：未执行。
- 不能标记为“集成测试通过”。
