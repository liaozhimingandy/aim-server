# AIM V1 Bug 修复报告

本轮遵循“定位根因 → 最小修复 → 回归验证”的流程。以下问题均已实际修改代码，并有对应测试或端到端证据。

## B-01 SDK 同步水位数据竞争

- 文件：`aim-core-sdk/internal/interaction/msg_sync.go`
- 根因：`syncedMaxSeqs` 是普通 `map[string]int64`，`pushTriggerAndSync`（WS 收包 goroutine）与定时/唤醒同步 goroutine 同时读写；结构体里已有 `syncedMaxSeqsLock` 但从未使用。
- 影响：并发 map 读写可导致进程 panic（Go 运行时检测）或水位读到撕裂值。
- 修复：新增 `getSyncedMaxSeq` / `setSyncedMaxSeq` / `snapshotSyncedMaxSeqs`，全部访问走 `RWMutex`；水位只允许单调前进，乱序回调不造成回退。
- 测试：`TestSyncedMaxSeqConcurrentAccess`（8 写 + 8 读 goroutine）；`go test ./internal/interaction/` PASS。

## B-02 截断拉取导致消息永久跳过

- 文件：`aim-core-sdk/internal/interaction/msg_sync.go`
- 根因：一次拉取后执行 `m.syncedMaxSeqs[conversationID] = seqs[1]`，直接把水位推到请求区间末尾，未考虑服务端 `Num` 限制只返回部分消息。
- 影响：当积压消息数大于单次拉取上限时，区间中段消息再也不会被拉取，属静默丢消息。
- 修复：新增 `advanceSyncedSeqByPull`，按本次真实返回的最后一条消息 Seq 推进；一条未收到则保持水位不变，下一轮继续补拉。
- 测试：`TestAdvanceSyncedSeqByPullFullRange`、`TestAdvanceSyncedSeqByPullTruncated`（1..100 只返回 1..5，水位必须停在 5）、`TestAdvanceSyncedSeqByPullEmpty`（nil map 不 panic 且不推进）。

## B-03 通知会话水位不推进

- 文件：同上
- 根因：B-02 的初版实现只统计 `resp.Msgs`，通知消息在 `resp.NotificationMsgs` 中，导致通知会话水位永远不前进。
- 影响：每次同步重复拉取同一批通知，造成重复回调与无效查询。
- 修复：`advanceSyncedSeqByPull` 同时接收普通消息与通知消息两个 map，取二者最大 Seq。
- 测试：`TestAdvanceSyncedSeqByPullNotification`。

## B-04 死代码 `syncMsgBySeqs`

- 文件：`aim-core-sdk/internal/interaction/msg_sync.go`
- 事实：全仓库无调用点。函数内 `pullMsgReq` 只设置 `UserID`，从未写 `SeqRanges`；请求失败分支 `continue` 前没有 `i++`，网络持续失败会死循环；`pullMsgResp.Msgs[conversationID].Msgs` 未判空；错误被吞掉后返回 nil。
- 处理：确认无反射/注册/跨包引用后删除该函数及其唯一辅助函数 `splitSeqs`。
- 验证：`go build ./...`、`go vet ./...` PASS。

## B-05 拉取结果 nil 保护

- 文件：同上
- 修复：`checkMessagesAndGetLastMessage` 对 map value 为 nil 的会话跳过；遍历消息时跳过 nil 元素。
- 测试：`TestAdvanceSyncedSeqByPullEmpty` 覆盖 nil value。

## B-06 网关在线状态写竞争

- 文件：`aim-server/internal/msggateway/user_map.go`
- 根因：`GetAllUserStatus` 持有 `RLock` 时执行 `userPlatform.Time = now`；`push` 同样写该字段，且 `RecvSubChange` 在只读锁下调用 `push`。
- 影响：典型 data race，可能导致状态时间错乱，`-race` 下必然报告。
- 修复：`Time` 改为 `atomic.Int64`（unix nano），读写均原子化；比较逻辑同步改为纳秒。
- 测试：`TestUserMapConcurrentStatus`（并发 Set 与 GetAllUserStatus/GetAll）。

## B-07 GetAll 暴露内部切片

- 文件：同上
- 根因：`GetAll` 直接返回 `result.Clients`，解锁后 `Set`/`DeleteClients` 会原地 append 或 `[:0]` 复用同一底层数组。
- 影响：调用方遍历过程中切片被改写，可能读到错乱 Client，且构成数据竞争。
- 修复：`GetAll` 返回 `append([]*Client(nil), ...)` 副本。
- 测试：`TestUserMapGetAllReturnsCopy`（后续 Set 不得改变已取快照）。

## B-08 搜索群消息空指针

- 文件：`aim-server/internal/rpc/msg/sync_msg.go`
- 根因：`SearchMessage` 中 `groupInfo := groupMap[groupID]` 后直接解引用；群已解散或本地缓存缺失时 map 返回 nil。
- 影响：任意已登录用户搜索历史群消息即可触发 rpc-msg panic。
- 修复：nil 时仅跳过群信息补充，消息本身正常返回。
- 验证：Server 全量编译与测试 PASS；该路径由 `SearchMessage` 单测缺失，列入待补测试项。

## B-09 通知拉取区间无上限

- 文件：同上
- 根因：通知会话把 `Begin..End` 逐条展开为 slice，`Num` 字段被忽略。
- 影响：构造超大区间可造成内存与 PG `ANY($2)` 查询放大（ authenticated DoS ）。
- 修复：`Begin<1` 归一为 1；`End<Begin` 直接跳过；按 `Num` 截断，并硬上限 1000 条/次。
- 说明：`IsEnd` 仍按原始 `End` 计算，客户端会继续拉取剩余区间，语义不变。

## B-10 GetMaxSeq 边遍历边 append

- 文件：同上
- 修复：使用独立的 `allConversationIDs` 切片构建查询集合，避免依赖 range 对切片长度的取值规则。

## 回归证据

- SDK：`go build ./...`、`go vet ./...`、`go test ./...`、`go test -tags integration ./msgtest/` 全部 PASS。
- Server：`go build ./...`、`go vet ./...`、`go test ./...` 全部 PASS。
- 端到端：`ws/send/offline/multi/unread/media/reconnect/seqlist` PASS；`offline` 阶段在修复前曾因 Redis Seq 缓存键缺少锁释放而超时失败，复跑后 `preSeq=359 postSeq=360` PASS。

## 需注意的过程记录

审计中曾对 Redis Seq 块边界做过一次“ off-by-one 修正”，端到端立即暴露 `seq safety: stale seq cache` 与 `GetMaxSeq` 超时（post=0）。核对 PG `Malloc` 语义后确认原实现正确（返回分配前水位），该修改已完整回滚，仅保留注释与无行为变化的说明。此事说明 Seq 相关改动必须以 E2E 为准，不能只靠静态推理。
