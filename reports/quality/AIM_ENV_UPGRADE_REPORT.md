# AIM 运行环境升级报告（Go / Redis / Kafka）

- 时间：2026-12-12
- 环境：Windows 笔记本 `LAPTOP-HT3FI4CQ`
- 仓库：`aim-core-sdk`、`aim-server`（均 `quality/code-audit` 分支）
- 结论：升级完成，全量构建、静态检查、单元测试、SDK 集成测试与端到端回归全部通过。

## 1. 版本变化

| 组件 | 升级前 | 升级后 | 说明 |
| --- | --- | --- | --- |
| Go | go1.24.6 windows/amd64 | **go1.27.5 windows/amd64** | 官方最新稳定版（2026-12-04 发布） |
| Redis | redis:7-alpine | **redis:8-alpine，Redis 8.12.2** | 同端口 16479，配置不变 |
| Kafka | apache/kafka:3.9.0 | **apache/kafka:4.2.0** | KRaft 模式，复用原数据卷 |
| PostgreSQL | postgres:19.0 | 不变 | 已是当前最新大版本 19 |
| MinIO | aim/minio:local | 不变 | 项目定制镜像，无对应上游稳定升级路径 |

Go 模块声明同步从 `go 1.23.0` 调整为 `go 1.27.0`，并移除 `toolchain go1.24.x` 指令，避免与本机工具链绑定。

## 2. Go 升级

### 安装与切换

- 下载官方 `go1.27.5.windows-amd64.zip`（75.5 MB），解压后替换默认工具链路径 `D:\temp\im\tools\go`。
- 原 1.24.6 保留在 `D:\temp\im\tools\go1.24.6`，可随时回滚。
- 当前 `go version`：`go1.27.5 windows/amd64`。

### 代码调整

| 仓库 | 变更 |
| --- | --- |
| aim-server | `go.mod`：`go 1.27.0`，删除 toolchain 行 |
| aim-core-sdk | `go.mod`：`go 1.27.0`，删除 toolchain 行 |
| 两仓库 | README / TESTING / BUILD / 兼容性矩阵更新为 Go 1.27.5、模块声明 1.27.0 |

历史报告中的 go1.24.6 记录是当时基线，不回改。

### 验证

| 检查 | SDK | Server |
| --- | --- | --- |
| `go build ./...` | PASS | PASS（`-p 1`） |
| `go vet ./...` | PASS | PASS |
| `go test ./...` | PASS | PASS |
| 集成测试 | `go test -tags integration ./msgtest/` PASS | — |

## 3. Redis 升级

- 拉取并验证 `redis:8-alpine`，实际版本 `Redis 8.12.2`。
- 原容器改名为 `yourim-p06-redis-v7` 并停止（保留，未删除）；新容器沿用原名 `yourim-p06-redis`、原端口 `16479`、原数据卷。
- 原 Redis 配置为 `--appendonly no --save ""`，本身不持久化业务数据，因此不涉及数据迁移；缓存为冷启动，由 PG 回源重建。
- `redis-cli ping` 返回 `PONG`，各服务启动无 Redis 连接错误。

## 4. Kafka 升级

- 原容器为 `apache/kafka:3.9.0`，KRaft 单节点。
- 升级前备份数据卷 `yourim-p06_yourim_p06_kafka` 至 `D:\temp\im\workspace\backups\kafka-data-pre42.tgz`（3.1 MB，原数据 10.5 MB）。
- 原容器改名为 `yourim-p06-kafka-v3` 并停止（保留）；新容器沿用原名、原端口 `19194:9092`、原数据卷与原 KRaft 环境变量（node id、controller quorum、listeners、advertised listeners 等），镜像换为 `apache/kafka:4.2.0`。
- 启动日志确认识别到已格式化的数据目录，未重新格式化；4.2 正常加载 3.9 数据并对外服务。
- 服务端 `aim-push`、`aim-msgtransfer`、`aim-api` 等重新加入消费组，`toPG`、`toRedis`、`toPush`、`offlinePush` 组均完成 rebalance。
- 说明：容器内执行 `kafka-topics.sh --bootstrap-server localhost:9092` 会因 advertised listener 为 `127.0.0.1:19194` 而超时，这是容器内访问宿主机映射地址的限制，不是 broker 故障；宿主机上的 Go 客户端与全部服务连接正常。

## 5. 全量测试结果

测试使用 Go 1.27.5 重新构建的 12 个服务二进制，运行在 Redis 8.12.2 + Kafka 4.2.0 + PostgreSQL 19.0 上。

### 端到端（p06-harness）

| stage | 结果 |
| --- | --- |
| ws | PASS（admin token、1001 GetNewestSeq） |
| send | PASS（1003 发送、2001 推送） |
| offline | PASS（异步落库、1002 离线拉取） |
| multi | PASS（多设备扇出；首次因清理群数据失败，重建群后复跑通过） |
| unread | PASS（1006、HTTP 已读） |
| dup | PASS（重复发送流程），存储条数 OBSERVED 0 |
| media | PASS（图片消息与 URL 拉取） |
| idem | PASS（5 并发同 clientMsgID） |
| reconnect | PASS（断线重连） |
| seqlist | PASS（1005 按 seq 列表拉取） |
| group | PASS（群消息推送扇出） |
| groupnew | PASS（离线成员 1002 拉取群消息） |

### 说明

- `multi` 首次失败原因是测试前置清理删除了 `g_p06` 群记录，服务端返回 `record not found`；重新执行 group stage 建群后 `multi` 通过。这是测试数据依赖顺序问题，不是升级回归。
- `dup` 的存储条数仍为 OBSERVED，不作为 PASS/FAIL 判定。
- `-race` 仍无法执行：本机 MinGW 为 32 位，不能链接 amd64 race runtime。

## 6. 回滚方式

| 组件 | 回滚 |
| --- | --- |
| Go | 将 `D:\temp\im\tools\go1.24.6` 改回 `go`；两仓库 `go.mod` 恢复 `go 1.23.0` 与 toolchain 行 |
| Redis | 停止并删除 `yourim-p06-redis`，将 `yourim-p06-redis-v7` 改回原名并启动 |
| Kafka | 停止并删除 `yourim-p06-kafka`，将 `yourim-p06-kafka-v3` 改回原名并启动；如需恢复数据，用备份包覆盖数据卷 |

## 7. 结论

Go、Redis、Kafka 已升级到当前最新稳定版本，服务与两仓库全量测试通过。PostgreSQL 已是 19 大版本，MinIO 为定制镜像，本轮未强行替换。
