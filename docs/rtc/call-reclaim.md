# RTC 通话回收与“永久忙”兜底

客户端发起通话时返回 `1804 RTCCallBusy`，通常不是客户端问题，而是服务端 `rtc_calls` 里存在
`state IN (1,2,3)` 的僵尸通话：它既没有 Webhook 终态事件，也查不到 LiveKit Room，导致
`start_call` 永远判定“对方正在通话中”。

本模块用三层机制保证活跃通话一定会被回收：

| 机制 | 触发条件 | 结果 |
| --- | --- | --- |
| Webhook 终态 | LiveKit 上报 `room_finished` / `participant_left` | 正常推进到 `state=7`，`end_reason` 取 LiveKit 原因 |
| 对账清扫 `runReconcile` | 连续 N 轮（默认 3）查不到 Room | `state=7`，`end_reason='room_missing'` |
| 绝对兜底 `sweepStaleActiveCalls` | 最后活动时间超过 `staleCallSeconds`（默认 3600s） | `state=7`，`end_reason='stale'` |

## 关键设计

1. **兜底清扫先于 LiveKit 查询执行。** `sweepStaleActiveCalls` / `sweepStaleActiveGroups` 是纯 DB
   操作，放在 `runReconcile` 之前，保证 LiveKit 不可用或 Webhook 长期失效时仍有回收路径。
2. **Room 缺失的证据门槛按通话年龄放宽。** 刚创建的通话可能还没有人连入媒体，Room 尚未被
   LiveKit 自动创建，此时“查不到 Room”不能算缺失。超过 `evidenceGraceSeconds`（默认 120s）后，
   Room 缺失本身即可推进终结，不再要求先收到过 `room_started` Webhook。
3. **最后活动时间取最大值。** `GREATEST(create_time, COALESCE(answered_time,0), COALESCE(update_time,0))`，
   避免被早期写入的旧时间戳误杀。
4. **群聊同构。** 群通话走 `endGroupCallSystem(..., "stale", msgStatusPending)`，同时清理 Room 与推送终态。

## 配置项（`rtc.reconcile`）

| 字段 | 默认 | 上限 | 说明 |
| --- | --- | --- | --- |
| `intervalSeconds` | 30 | — | 对账轮询间隔 |
| `missingRounds` | 3 | — | 连续缺失轮次阈值 |
| `evidenceGraceSeconds` | 120 | 3600 | Room 缺失证据门槛的宽限期 |
| `staleCallSeconds` | 3600 | 86400 | 活跃通话绝对兜底时长 |
| `cleanupMaxAttempts` | 8 | 100 | Room 清理重试次数 |
| `cleanupRetrySeconds` | 10 | — | Room 清理基础退避 |

生效值会在启动日志 `rtc media reconcile loop enabled` 中打印，便于核对线上配置是否生效。

## 可观测性

- `rtc_webhook_events`：`status` 0=pending / 1=done / 2=failed / 4=dead；终态原因写入 `outcome`。
- `rtc_reconcile_anomalies`：Room 缺失、清理失败等异常落库。
- Prometheus 指标见 `pkg/common/prommetrics/rtc.go`。

## 排障清单

```sql
-- 当前是否还有活跃通话
SELECT call_id, user_id, peer_user_id, state, create_time, answered_time, update_time
FROM rtc_calls WHERE state IN (1,2,3) ORDER BY create_time DESC;

-- Webhook 是否在写入
SELECT status, outcome, count(*) FROM rtc_webhook_events
WHERE create_time > (extract(epoch from now())*1000)::bigint - 3600000
GROUP BY 1,2 ORDER BY 3 DESC;
```

若 `rtc_webhook_events` 长时间没有新增，优先检查 LiveKit 的 webhook 地址与 HTTP 状态码；
Webhook 不写入时，系统仍会依靠对账 + 绝对兜底回收通话，但终态原因会是
`room_missing` 或 `stale`，而非 LiveKit 的真实原因。
