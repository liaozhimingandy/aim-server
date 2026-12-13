# AIM 消息链路可靠性审计报告

链路：客户端 → SDK → Gateway(WS) → rpc-msg → Kafka(toMongo) → msgtransfer → Redis Seq / PG → Kafka(toPush) → push → Gateway → 客户端。

## 1. 本轮修复对可靠性的影响

### 1.1 SDK 同步水位（P1）

原实现把水位直接推进到请求区间末尾，服务端一次最多返回 `Num` 条，积压超过上限时中间消息永远不会再拉取。修复后：

- 只推进到实际收到的最后一条消息 Seq；
- 普通消息与通知消息分别计算后取最大值；
- 一条都未收到时保持水位，下一轮继续补拉；
- 水位单调递增，乱序 push 不会回退。

这直接消除了“离线补拉漏消息”和“通知重复拉取”两类问题。

### 1.2 服务端通知拉取上限（P2）

通知会话说 `Begin..End` 逐条展开，原先无上限且忽略 `Num`。现按 `Num` 截断并硬限制 1000 条/次，`IsEnd` 仍基于原始 `End`，客户端会继续翻页，不会漏消息。

### 1.3 服务端搜索空指针（P1）

群缓存缺失会 panic，导致 rpc-msg 进程崩溃、在途消息全部中断。已修复。

## 2. 幂等与重试

- `msg_idempotency` 以 `(user_id, client_msg_id)` 唯一键做 Reserve；重放请求返回既有 `serverMsgID`。
- 端到端 `idem`：3 轮重放返回同一 `serverMsgID`；5 并发只产生 1 个唯一 ID，无错误。
- `dup` 阶段第二次发送同一 ClientMsgID 返回相同 `serverMsgID`；存储层不再新增行（OBSERVED，符合幂等设计）。
- 租约：`RESERVED` 超过阈值可被新请求接管；接管后复用旧 Seq，可能出现空洞（允许）但不会复用已使用 Seq。

## 3. Kafka

- 消费端按 `conversationID` 分区键保序；批次处理完成后逐条 `MarkMessage`。
- 失败重试：仅对明确可重试错误返回给 sarama；处理成功的消息先行标记。
- `batch acknowledged` 日志包含 `partition/total/marked/blocked`，可观测。
- 风险：`seq is invalid` 被判定为毒消息，记日志后跳过并提交位点，**没有 DLQ**。若因批次顺序校验误判，会把正常新消息一起丢掉。该风险未在本轮修改，原因是需要新增 DLQ 存储/话题并确认运维方案。

## 4. Seq 安全

- PG 为唯一高水位来源，`Malloc` 在事务内行锁 + `GREATEST`，不会回退。
- Redis 分配前校验 `LAST` 与 PG `max_seq`：
  - `LAST < pgMax`：删除缓存重建（端到端日志已出现该分支并自动恢复）；
  - `LAST > pgMax`：拒绝分配，避免复用。
- Redis 丢失或回滚后，最坏情况是产生空洞，不会复用已分配 Seq。
- 端到端 `offline`：修复前 `post=0`（缓存锁未释放导致 GetMaxSeq 超时），复跑 `preSeq=359 postSeq=360` PASS。

## 5. 端到端覆盖

| 阶段 | 验证内容 | 结果 |
|---|---|---|
| ws | 建连、1001 GetNewestSeq | PASS |
| send | 单聊发送 + 2001 推送 + Seq | PASS（seq=359） |
| offline | 离线消息落库、重连后 1002 补拉 | PASS（pre=359 post=360） |
| multi | 多端扇出（u_a 两端、u_b） | PASS |
| unread | 1006 max/hasRead、HTTP 已读 | PASS |
| media | 图片/文件上传、接收方拉取、URL 可访问 | PASS |
| reconnect | 断线重连后会话恢复 | PASS |
| seqlist | 1005 按显式 Seq 拉取 | PASS |
| idem | 重放与并发幂等 | PASS |
| dup | 同 ClientMsgID 两次发送 | serverMsgID 相同；存储条数 OBSERVED |
| group/groupnew | 建群/群消息（上一轮已 PASS，本轮未重复，避免已存在群冲突） | NOT_TESTED（本轮） |

## 6. 未解决可靠性项

1. Kafka 毒消息无 DLQ（P1）。
2. 混合新旧 Seq 的批次可能触发 `seq is invalid`，与 1 同源（P1/P2）。
3. `BatchInsertChat2DB` 对 `msgList[0].Seq` 的连续性假设较强，建议改为逐条 upsert 或按 Seq 分组写入（P2）。
4. SDK 是否能在服务端部分失败（某会话 `continue`）时正确重试，当前依赖水位不前进触发下一轮；缺少专门的故障注入测试（P2）。

## 7. 结论

主链路在正常与常见异常（离线、重连、并发幂等、Seq 缓存失效）下通过端到端验证；毒消息处理仍是最大剩余风险，需专项设计。
