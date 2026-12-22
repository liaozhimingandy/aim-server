# AIM Server 运维文档

面向值班与日常维护。所有命令以 Linux 为例；Windows 开发机的差异在 4.2 单独说明。数据库唯一持久层为 PostgreSQL 19，Redis 与 Kafka 均为可重建或可补偿的中间层，RustFS 保存对象文件。

## 1. 运行视图与健康判定

14 个常驻进程（API 与网关各 2 实例时）：

```
aim-rpc-auth  aim-rpc-user  aim-rpc-friend  aim-rpc-group  aim-rpc-qr  aim-rpc-conversation
aim-rpc-msg   aim-rpc-third aim-push       aim-msgtransfer aim-api(x2) aim-msggateway(x2)
```

健康判定四层，缺一不可：

| 层级 | 判定方式 | 通过标准 |
| --- | --- | --- |
| 进程 | `pgrep -af aim-` | 进程数与预期一致，重启次数不增长 |
| 端口 | `ss -lntp` | 10002 / 10001 / 10140 / 10170 / 10200-10340 / 12340 全部 LISTEN |
| 存储 | `psql -c 'select 1'`、`redis-cli ping`、`kafka-topics --list` | 无超时、无认证失败 |
| 业务 | 管理员 token + 发消息 + 对端收到推送 | `errCode=0`，PG 中 `msg_idempotency.status='PERSISTED'` |

Prometheus 抓取地址由各 `aim-*.yml` 的 `prometheus.ports` 决定（网关与 RPC 默认 12xxx 段）。AIM 已使用静态服务解析，外部 Prometheus 直接按固定端口 `static_configs` 抓取，不再依赖 `/prometheus_discovery/*` 接口。

## 2. 日常巡检（建议每 5 分钟一次的脚本化检查）

```bash
# 2.1 错误日志（只看近 10 分钟）
for f in /opt/aim/logs/aim-*.err.log; do
  [ -s "$f" ] && echo "== $f" && tail -n 20 "$f"
done

# 2.2 数据库
psql "$PGDSN" -c "select count(*) from pg_stat_activity where datname='aim'"
psql "$PGDSN" -c "select version, applied_at from schema_migrations order by version"
psql "$PGDSN" -c "select count(*) filter (where status<>'PERSISTED'), count(*) from msg_idempotency where create_time > (extract(epoch from now())-600)*1000"

# 2.3 Kafka 消费延迟
kafka-consumer-groups.sh --bootstrap-server $KAFKA --describe --group <toPGGroupID>

# 2.4 Redis 内存与键数量
redis-cli info memory | grep used_memory_human
redis-cli dbsize
```

告警建议阈值：

| 指标 | 建议阈值 | 含义 |
| --- | --- | --- |
| `msg_idempotency` 非 PERSISTED 占比 | > 0.5% 持续 5 分钟 | 转储链路阻塞，消息只到 Redis 未落 PG |
| Kafka `toPG` lag | > 10000 | 消费能力不足或消费组停止 |
| PG 活跃连接 | > `maxOpenConns * 服务实例数 * 0.8` | 连接泄漏或慢查询堆积 |
| PG 单查询 P99 | > 200ms | 索引缺失或表膨胀 |
| Redis `used_memory` | > 60% 上限 | 会话/Seq 键增长过快，需评估淘汰策略 |
| 网关 WS 连接数 | > `websocketMaxConnNum * 0.8` | 需要扩容实例或提高上限 |

## 3. 日志

- 目录由 `log.yml#storageLocation` 决定，按服务名分流；`err.log` 只应包含真正错误。
- 关键日志锚点：
  - `rpc server request/response` — 含 `operationID`、`method`、`req/resp`，是链路排查主线索。
  - `record not found` — 多数是缓存空值或数据未写入，见第 10 节。
  - `migration ... checksum changed` — 已应用迁移被改动，必须回退文件，禁止忽略。
- `operationID` 由客户端或 API 中间件生成，跨 API→RPC→网关全链路透传，**按 operationID 串联日志是首选手段**。

## 4. 进程管理

### 4.1 启动/停止顺序

停止：`aim-msgtransfer` → `aim-push` → `aim-msggateway` → `aim-api` → 各 RPC。
启动：基础设施 → 各 RPC → `aim-push` → `aim-msgtransfer` → `aim-api` → `aim-msggateway`。

原因：先停转储可避免消费到半提交状态；先起 RPC 可避免 API/网关启动即报 RPC 不可达。

### 4.2 强制终止的正确姿势

- Linux：`kill -TERM` 后等待 5 秒，仍不退再 `kill -KILL`；网关持有大量 WS 连接，`TERM` 会触发客户端重连，属预期。
- Windows 开发机：`Stop-Process` / `taskkill` 对 `aim-*.exe` 与 docker 进程会挂起，必须用
  ```powershell
  Get-CimInstance Win32_Process | Where-Object { $_.Name -like 'aim-*.exe' } |
    ForEach-Object { Invoke-CimMethod -InputObject $_ -MethodName Terminate }
  ```
- 脱离当前终端会话启动服务，使用 `cmd /c start /b` 包装脚本（直接 `Start-Process` 的子进程会随父 shell 退出被杀）。

## 5. PostgreSQL 19 运维

### 5.1 连接与账号

```bash
export PGDSN='postgres://aim:aim123@127.0.0.1:15432/aim?sslmode=disable'
psql "$PGDSN"
```

生产建议：应用账号只授予 `SELECT/INSERT/UPDATE/DELETE` 与迁移所需 `CREATE`；禁止业务账号拥有 `SUPERUSER`。

### 5.2 表与数据量分布（核心表）

| 表 | 作用 | 增长特征 |
| --- | --- | --- |
| `message` | 消息主体，按 `(conversation_id, seq)` 唯一 | 线性增长，最大表 |
| `msg_idempotency` | ClientMsgID 幂等记录 | 与消息同量级，可定期归档 |
| `conversation` | 会话元数据与已读 Seq | 用户×会话数 |
| `seq_conversation` / `seq_user` | 全局 Seq 分配 | 行数少，更新频繁 |
| `version_log` | 增量同步版本日志 | 与好友/群变更量相关 |
| `object` / `log` | 对象元数据、客户端日志 | 中低速增长 |

表名统一使用单数（`0013` 迁移由复数改为单数）。`users`、`groups` 因为 PostgreSQL 保留字不能直接做表名，分别叫 `app_user`、`app_group`；`schema_migrations` 是迁移框架自用表，保持原样。

`0004` 迁移后已不存在 `message_deletions`、`version_states`、`subscribe_users`，若发现这些表说明迁移未执行。

### 5.3 慢查询与索引

```sql
-- 当前最耗时的语句
select query, calls, mean_exec_time, total_exec_time
from pg_stat_statements order by total_exec_time desc limit 10;

-- 未被使用的索引（谨慎删除，先观察一个业务周期）
select indexrelname, idx_scan from pg_stat_user_indexes
where idx_scan = 0 and schemaname='public' order by relname;
```

已知约束：`message` 仅有 `messages_pkey`、唯一约束 `messages_conv_seq_uq`、`messages_client_idx`、`messages_sender_idx` 四个索引（索引名沿用建表时的命名，重复的 `messages_conv_seq_idx` 已由 `0004` 删除）。新增索引前先确认查询模式，避免写放大。

### 5.4 膨胀与维护

```sql
select relname, n_dead_tup, last_autovacuum from pg_stat_user_tables
order by n_dead_tup desc limit 10;
```

`message` 高频更新 `is_read`、`update_time`，若 `n_dead_tup` 持续偏高，对单表执行 `VACUUM (ANALYZE) message;`；不要在大表上随意 `VACUUM FULL`（会持有排他锁）。

### 5.5 备份与恢复

```bash
# 逻辑备份（推荐每日 + 变更前）
pg_dump -Fc -f /backup/aim_$(date +%F_%H%M).dump "$PGDSN"

# 恢复
pg_restore -d "$PGDSN" --clean --if-exists /backup/aim_2026-01-01_0300.dump
```

- 必须同时备份 `schema_migrations`（在同一个 dump 内），否则恢复后重复执行迁移会因 checksum 缺失重新跑 DDL。
- 物理备份（PITR）依赖 WAL 归档，恢复时注意 PG 版本必须为 19.x。
- 恢复演练每季度一次：恢复到临时库后跑第 12 节一致性 SQL。

### 5.6 迁移管理

- 只追加，不改历史文件。新增变更 `0005_*.sql`，本地先 `migrateOnStart: true` 验证。
- 多实例启动由咨询锁串行化，日志出现 `acquire migrate lock` 等待属正常，超过 30 秒需检查是否有长事务占用。
- 迁移失败会阻止服务启动，属于保护行为；禁止用 `delete from schema_migrations` 绕过。

## 6. Redis 运维

键空间按前缀分域，排查时先 `scan` 再判断类型：

| 前缀 | 类型 | 说明 |
| --- | --- | --- |
| `CONVERSATION_IDS:<userID>` | set/hash | 用户的会话 ID 集合 |
| `SEQ_USER_READ/MIN/MAX:<userID>` | string | 已读/最小/最大 Seq |
| `GROUP_MEMBER_IDS:<groupID>` | set | 群成员 ID |
| `GROUP_INFO:<groupID>` / `GROUP_MEMBER_INFO:<groupID>-<userID>` | string(json) | 群信息缓存（rockscache） |
| `MSG_IDEMPOTENCY:*` | string | 幂等短路缓存 |

常见问题与处置：

1. **类型错乱**：历史环境复用同一 Redis 时，`CONVERSATION_IDS:u_a` 可能是 hash 而代码按 set 读取，报 `WRONGTYPE`。处置：确认该键无其他项目依赖后 `DEL`，由服务重建。
2. **脏键导致空结果**：`SEQ_*` 类型错乱会让 `GetMaxSeq` 返回空，表现为拉不到历史消息。处置：删除对应用户 Seq 键并重启 `aim-rpc-msg`（进程内 `rpccache` 会缓存空结果）。
3. **缓存穿透保护**：rockscache 对不存在的对象会缓存空值；直接改库后必须删除对应 `GROUP_*`/好友缓存键，或重启相关 RPC。

容量规划：单连接状态与 Seq 键占主要内存，按"在线用户 × 每用户 5~10 键"估算；禁止对业务键配置随机淘汰策略（`allkeys-lru`），否则丢键会直接影响 Seq 连续性。

## 7. Kafka 运维

- topic：`toRedis`（网关→转储）、`toPush`（转储→推送）、`toPG`（转储→落库）。
- 消费组名见 `kafka.yml#toRedisGroupID`、`toPGGroupID`；重置 offset 前必须确认没有其他项目共用同一消费组。
- 消费延迟排查顺序：`lag` 是否增长 → 消费者进程是否存活 → PG 是否慢（`toPG` 卡住通常是落库慢）→ 分区数是否足够。
- 消息重复投递由 `msg_idempotency` 唯一键 `(conversation_id, sender_id, client_msg_id)` 兜底，重放不会产生重复消息行；但**禁止**用重放来"补数据"，会造成 Seq 空洞以外的副作用（推送重复、会话未读异常）。
- 磁盘满或 broker 不可用时，网关仍会接受发送（写入失败会返回错误码），因此必须监控 broker 可用性，不能以"发送接口成功"作为端到端成功依据。

## 8. RustFS / 对象存储

- bucket 建议私有；`publicRead: false` 时客户端通过 `/object/access_url` 或预签名 URL 访问。
- 常用排查：上传返回 URL 但下载 403 → 检查 `endpoint`/`bucketURL` 与签名时钟偏差（>15 分钟即失败）；内网可访问而客户端不可访问 → 检查 `internalAddress` 与 `externalAddress` 是否分别配置。
- 清理：对象删除只删元数据与索引，物理文件按生命周期策略回收，避免误删仍在消息体中引用的对象。

## 9. 监控接入

- 独立部署 Prometheus（参考 `deploy/monitoring/docker-compose.yml` 与 `config/prometheus.yml`），静态抓取各服务 `prometheus.ports`。AIM 应用栈不再内置 Prometheus/Grafana/Alertmanager。
- 必备面板：API QPS/错误码分布（`errCode` 维度）、网关在线连接数、Kafka lag、PG 连接数与慢查询、`msg_idempotency` 状态分布、Redis 内存。
- 告警优先级：P0 = PG 不可用 / 落库持续失败；P1 = Kafka lag 激增 / 网关连接骤降；P2 = 单服务重启 / 慢查询抬头。

## 10. 故障处置手册

| 现象 | 定位 | 处置 |
| --- | --- | --- |
| 发送接口返回 `errCode=500` 且 `errDlt` 含 `record not found` | 群/用户/会话元数据缺失，或缓存空值 | 核对 PG 是否有该 group/user 行；删除对应缓存键；重启 `aim-rpc-msg` 清进程内缓存 |
| 发消息成功但对端收不到 | 网关未连、push 未消费、`isOnlineOnly` 为真 | 查网关日志 `PushMessages`、Kafka `toPush` lag、消息体 `isOnlineOnly` |
| 拉取历史为空但库里有数据 | Redis `SEQ_*` 异常 / `rpccache` 空值 | 见 6.2、6.3 |
| `errCode=1202 group id existed` | 测试数据复用，群已存在 | 清理测试群行与 `GROUP_*` 键后重试（生产环境应换新 groupID） |
| token 被踢 `errCode=1506` | 同平台重复登录或管理员强制下线 | 预期行为；客户端需重新 `get_user_token` 并重连 |
| 消息重复入库 | Kafka 重放或客户端重试 | 校验 `msg_idempotency` 唯一约束是否生效；禁止手工插入幂等行 |
| 服务启动即退出，日志 `require 19.x` | 连到了非 19 版本 PG | 修正 DSN 或升级数据库，禁止改代码放宽校验 |
| 启动报 `checksum changed` | 有人改了已应用的迁移文件 | `git checkout` 还原该 SQL，改为追加新迁移 |
| 迁移卡住不结束 | 长事务占用咨询锁 | `select * from pg_locks where locktype='advisory'`，定位并结束阻塞会话 |
| 网关反复重连 | WS 端口/代理超时、token 过期 | 检查 10001 可达性、代理 idle timeout、token 有效期 |
| 大量 `context deadline exceeded` | RPC 超时，多为 PG 慢查询或连接池耗尽 | 查 PG 活跃连接与慢查询，必要时临时提高 `maxOpenConns` |

## 11. 数据一致性校验（发布后与每日）

```sql
-- 消息唯一性：行数必须等于 distinct server_msg_id
select count(*) as rows, count(distinct server_msg_id) as uniq from message;

-- 幂等终态：不应存在长期 PENDING
select status, count(*) from msg_idempotency group by status;

-- Seq 连续性（按会话抽查，允许空洞仅出现在撤回/删除场景）
select conversation_id, count(*) as cnt, min(seq), max(seq)
from message group by conversation_id order by cnt desc limit 20;

-- 群成员与群存在性
select count(*) from group_member gm left join app_group g on gm.group_id=g.group_id where g.group_id is null;
```

## 12. 容量与扩容

- 纵向：先加 PG 连接与内存，再考虑分区（`message` 可按 `conversation_id` 哈希分区，需停机评估）。
- 横向：RPC 无状态，可加实例并在 `discovery.yml` 增地址；网关多实例由 `longConnSvr.ports` 与 `-i` 索引决定；转储与推送按 Kafka 分区扩容，分区数变更需要重建 topic。
- Redis 单实例是当前瓶颈点，扩容前先评估键空间能否按用户哈希拆分。

## 13. 变更检查清单

1. `go build -p 1 ./...`、`go vet ./...`、`go test -p 1 ./pkg/...` 全绿。
2. 新增迁移只追加、不改历史，本地已跑通 `migrateOnStart`。
3. 端到端 11 个阶段回归全 PASS（ws / send / idem / dup / offline / media / multi / unread / group / groupnew / reconnect）。
4. 发布前后各跑一次第 11 节一致性 SQL。
5. 回滚方案已确认（二进制可回退、迁移向后兼容）。
6. 配置变更同步更新 `docs/CONFIGURATION.md` 与本仓库 `config/` 样例。
