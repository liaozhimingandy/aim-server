# SDK / Server 协议兼容规范

> **本文件是 AIM 协议兼容性的唯一权威来源。** `aim-core-sdk/docs/PROTOCOL_COMPATIBILITY.md` 与 `AIM_V1_COMPATIBILITY_MATRIX.md` 已删除（内容过期且与真实代码冲突，见第 12 节）。
> 任何协议结论以本文件为准；如发现本文件与代码不符，改本文件，不要另建副本。

## 1. 三端基线

| 实现 | 分支 | HEAD | 状态 |
| --- | --- | --- | --- |
| Go Server | `aim-server@main` | `85f015d0` | 生产基线 |
| Go SDK | `aim-core-sdk@quality/code-audit` | `a71f887f` | 可用，已与 Server 联调 |
| Rust SDK | `aim-core-sdk@refactor/rust-core` | — | **骨架**，17 个 `.rs`，未联调 |

协议源：`third_party/aim-protocol/`，两仓库各一份，**必须逐字节一致**：

```bash
diff -r aim-server/third_party/aim-protocol aim-core-sdk/third_party/aim-protocol && echo in-sync
```

## 2. HTTP 契约

| 项 | 规定 | 源码 |
| --- | --- | --- |
| 方法 | 全 POST（例外：`GET /third/prometheus`、`GET /object/*name`） | `internal/api/router.go` |
| `operationID` | **POST 必填**，缺失返回 `1001`（`header must have operationID`） | `third_party/aim-tools/mw/gin.go:63` |
| `token` | POST 必填（白名单除外），缺失返回 `1001`（`header must have token`） | `mw/gin.go:79` |
| 白名单 | 前缀匹配 `/auth/get_admin_token`、`/auth/parse_token` | `router.go:318` |
| 响应 | `{errCode, errMsg, errDlt, data}`，成功判定 `errCode == 0` | `pkg/apiresp` |
| content | JSON 原生（不 base64） | — |

`operationID` 不是"建议项"：SDK 的 `http_client.go:75-81` 在 context 里取不到就直接报错，不为空才发请求。两端一致。

## 3. WebSocket 握手

SDK 实际拼的 URL（`internal/interaction/long_conn_mgr.go:922-926`）：

```
<wsAddr>?sendID=<userID>&token=<jwt>&platformID=<n>&operationID=<opid>&isBackground=<bool>
        [&compression=gzip]          # IsCompression 默认 true，即默认带上
```

**SDK 不发 `sdkType`。** 服务端 `context.go:169-175` 的规则是：

| `sdkType` 值 | 服务端行为 |
| --- | --- |
| 空 | 自动补为 `go`（`GoSDK`） |
| `go` / `js` | 接受 |
| 其它 | 拒绝（`1602 ConnArgsErr`） |

即 `sdkType` 是**可选字段，缺失不等于错误**。Rust SDK 可以不带，也可以显式带 `js`。

服务端校验（`context.go:156-178`，任一失败即 `1602`）：

| 参数 | 规则 |
| --- | --- |
| `operationID` | 非空 |
| `token` | 非空 |
| `sendID` | 非空 |
| `platformID` | 必须是合法平台号 |
| `sdkType` | 空 → `go`；仅 `go`/`js` |
| `isMsgResp` | 可选，非 bool 报错 |
| `compression` | 缺省时回落到同名 header；值 `gzip` 生效 |

合法平台号（`third_party/aim-protocol/constant`）：

| ID | 平台 | ID | 平台 |
| --- | --- | --- | --- |
| 1 | iOS | 7 | Linux |
| 2 | Android | 8 | AndroidPad |
| 3 | Windows | 9 | iPad |
| 4 | macOS | 10 | **Admin（禁止建连）** |
| 5 | Web | 11 | HarmonyOS |
| 6 | MiniWeb | | |

`sendID` 必须与 token 内的 `userID` 一致、`platformID` 必须与 token 一致，否则 `1502`（`internal/msggateway/ws_server.go:450-458` 的 `validateRespWithRequest`）。

## 4. 心跳与超时（两端常量对照）

这是最容易踩坑的地方，两端常量**已经对齐**：

| 常量 | SDK | Server | 差异后果 |
| --- | --- | --- | --- |
| `writeWait` | 10s | 10s | 一致 |
| `pongWait`（读超时） | 30s | 30s | 一致 |
| `pingPeriod` | `pongWait*8/10` = **24s** | `pongWait*9/10` = **27s** | SDK 先发，安全 |
| `maxMessageSize` | **1 MiB** | **1 MiB** | 一致（2026-12-15 由 51200 上调） |

源码：SDK `internal/interaction/long_conn_mgr.go:50-59`；Server `internal/msggateway/constant.go:61-74`。

### 两个必须知道的结论

1. **SDK 自带心跳**：`long_conn_mgr.go:518-544` 用 ticker 每 24s 发一次 WS **ping 控制帧**，不依赖服务端主动 ping。服务端只在 `platformID == 5`（Web）时启用 27s ping（`ws_server.go:532-533`），其它平台不发。
2. **单帧上限是 1 MiB，两端一致**：服务端 `maxMessageSize = 1024 * 1024`，SDK 读侧同样是 1 MiB，并在**发送侧**新增了前置校验（`long_conn_mgr.go` 的 `writeBinaryMsgNoLock`：先算压缩后 payload 长度，超限直接返回 `ErrArgs`）。历史上服务端是 51200（50 KiB）、SDK 只设读上限不做发送校验，一条 60 KB 的文本会正常发出然后被服务端 `close 1009` 掐断，表现为"随机掉线"；现在超限会在发送前拿到可定位的错误：`ws frame size %d exceeds maxMessageSize %d, content too large or message contains oversized attachments`。文本消息的实际上限由这条约束决定，不是 `MaxContentBytes`。

## 5. Envelope 与 msgIncr

上行/下行帧都是 JSON，内层 `data` 是 base64(protobuf)：

```json
{"reqIdentifier":1003,"token":"...","sendID":"...","operationID":"...",
 "msgIncr":"u_demo_a_1723456789012","data":"<base64(MsgData)>"}
```

| 字段 | 约束 | 源码 |
| --- | --- | --- |
| `msgIncr` | **必填**（`validate:"required"`） | `internal/msggateway/message_handler.go:48` |
| `msgIncr` 格式 | Go SDK 用 `<sendID>_<operationID>` | `internal/interaction/ws_resp_asyn.go:55-57` |
| 响应匹配 | 服务端把请求的 `msgIncr` 原样回填 | `message_handler.go:58,95` |
| `reqIdentifier` | 响应与请求相同 | 同上 |
| `token` | 每帧都带（SDK 首帧校验后仍会带） | `long_conn_mgr.go:662` |

> Rust SDK **不需要**复制"sendID_operationID"这个格式，只要保证单连接内唯一即可；服务端只做回填，不解析格式。

## 6. MsgData 字段编号

来源：`third_party/aim-protocol/sdkws/sdkws.proto`。

| # | 字段 | 类型 | # | 字段 | 类型 |
| --- | --- | --- | --- | --- | --- |
| 1 | `sendID` | string | 15 | `sendTime` | int64 |
| 2 | `recvID` | string | 16 | `createTime` | int64 |
| 3 | `groupID` | string | 17 | `status` | int32 |
| 4 | `clientMsgID` | string | 18 | `isRead` | bool |
| 5 | `serverMsgID` | string | 19 | `options` | map<string,bool> |
| 6 | `senderPlatformID` | int32 | 20 | `offlinePushInfo` | OfflinePushInfo |
| 7 | `senderNickname` | string | 21 | `atUserIDList` | repeated string |
| 8 | `senderFaceURL` | string | 22 | `attachedInfo` | string |
| 9 | `sessionType` | int32 | 23 | `ex` | string |
| 10 | `msgFrom` | int32 | | | |
| 11 | `contentType` | int32 | | | |
| 12 | `content` | **bytes** | | | |
| 14 | `seq` | int64 | | | |

**编号 13 空缺**，历史原因，永不复用。新增字段只能追加 24 起。

`content` 是 `bytes`：101 存 UTF-8 原文，102–110 存 JSON 的 UTF-8 字节。JSON 编码为 base64 是 protobuf 的默认行为，不是业务约定。

## 7. 下行操作码

| 码 | 语义 | 客户端应有行为 |
| --- | --- | --- |
| 2001 | 新消息推送 | 按 `serverMsgID` 去重，按 `seq` 入队 |
| 2002 | 被踢下线 | 停止重连、清 token、不再重试 |
| 2003 | 登出 | 同 2002 |
| 2005 | 在线状态变更 | 更新订阅表 |
| 3001 | 数据处理错误 | 记日志，不致命 |

上行码表见 [WEBSOCKET_PROTOCOL](WEBSOCKET_PROTOCOL.md)。

## 8. 错误码

与 `pkg/common/servererrs/code.go` 严格同值：

| 码 | 名称 | 处理策略 |
| --- | --- | --- |
| 1501 | `TokenExpiredError` | 重新取 token |
| 1502 | `TokenInvalidError` | 重新取 token（并检查 sendID/platformID 是否与 token 一致） |
| 1503 | `TokenMalformedError` | 令牌被截断/篡改，重新取 |
| 1504 | `TokenNotValidYetError` | 检查两端时钟 |
| 1505 | `TokenUnknownError` | 重新取 |
| 1506 | `TokenKickedError` | **不要自动重连**，等用户重新登录 |
| 1507 | `TokenNotExistError` | 重新取 |
| 1601 | `ConnOverMaxNumLimit` | 退避重连，避免雪崩 |
| 1602 | `ConnArgsErr` | 参数错误，修正后再连 |

判断用 `errCode`，**不要**匹配 `errMsg` 文案。

## 9. ID 与 Seq 语义

| 标识 | 生成方 | 语义 | 约束 |
| --- | --- | --- | --- |
| `clientMsgID` | 客户端 | 幂等键 | 同 `(conversation, sender)` 内唯一；重试必须复用 |
| `serverMsgID` | 服务端 | 全局唯一主键 | 客户端去重依据 |
| `conversationID` | 服务端规则（AIM ID Standard 1.1） | 会话作用域 | `si_`/`sn_`/`n_`/`sg_`/`g_` |
| `seq` | 服务端（msgtransfer） | 会话内单调递增 | 从 1 开始，**允许空洞** |

### 幂等的真实行为

服务端以 `msg_idempotency(conversation_id, sender_id, client_msg_id)` 唯一约束兜底，重复请求返回**同一 `serverMsgID`/`seq`**。客户端必须把"重复请求返回同一结果"当正常，不能当异常重试。

### Seq 允许空洞

Seq 由 Redis 按块预分配（单聊 `50+size`、群聊 `100+size`）。进程在块用完前崩溃，块内剩余号段就永远跳过——所以 **Seq 不连续是正常的**。

客户端必须按"取 maxSeq → 拉 `[localMax+1, maxSeq]` → 推水位"处理，不能要求逐号递增。Go SDK 的 `internal/interaction/msg_sync.go` 就是这么做的：`setSyncedMaxSeq` 单调推进、永不回退。

## 10. 离线同步契约

```
① 取各会话 maxSeq
② pull_msg_by_seq(begin = localMax+1, end = maxSeq, num = N)
③ 用响应里的 endSeq 推进本地水位，重复直到 isEnd
```

服务端**不会主动补发**。断线期间的推送全部丢失，只能靠上面的拉取恢复。

## 11. 兼容矩阵

| 能力 | Go SDK | Rust SDK | Server | 结论 |
| --- | --- | --- | --- | --- |
| HTTP 调用（带 operationID） | 支持 | 未实现 | 支持 | — |
| 取 token | 外部注入 | 未实现 | 支持 | 业务后端签发 |
| WS 握手 | 支持 | 未实现 | 支持 | — |
| 心跳（客户端 ping） | 支持（24s） | 未实现 | 支持 | — |
| 发消息（1003） | 支持 | 未实现 | 支持 | — |
| 拉消息（1002） | 支持 | 未实现 | 支持 | — |
| 推送接收（2001） | 支持 | 未实现 | 支持 | 客户端需去重 |
| 被踢处理（2002） | 支持 | 未实现 | 支持 | — |
| Seq 空洞容忍 | 支持 | 未实现 | — | 必需能力 |
| gzip 压缩 | 支持（默认开） | 未实现 | 支持 | — |
| 本地存储 | SQLite | 未实现 | — | Rust 需自设计 |
| 101–110 消息 | 支持 | 未实现 | 支持 | — |
| 107 / 114 | 部分 | 未实现 | 仅校验 JSON | 双方都不完整 |

## 12. 被旧文档证伪的说法

删除的两份旧文档里有 8 处与当前代码直接矛盾，这也是本次只保留一份的原因：

| 旧文档说法 | 当前事实 | 证据 |
| --- | --- | --- |
| MongoDB 7.0 是唯一消息存储 | **MongoDB 已完全移除**，消息存 PostgreSQL 19 | `pkg/common/storage/db/pg/` |
| "PostgreSQL 未引入" | 恰恰相反，PG 是唯一持久化库，17 张表 | `information_schema` 实查 |
| Kafka 3.9.0，topic `toRedis`/`toMongo` | Kafka 4.2.0，topic `toRedis`/`toPG`/`toPush`/`toOfflinePush`/`toPG.dlq`，**无 toMongo** | `config/kafka.yml` |
| MinIO，10005/10006 | 已迁移 RustFS 1.0.7，S3 API 9000 | `deploy/` |
| SDK Commit `5f8f206f` | `a71f887f` | `git log` |
| Server Commit `8258b8b1` | `85f015d0` | `git log` |
| 路径 `openim-api`、`third-rpc` | `aim-api`、`rpc-third` | `cmd/` |
| 包名 `pkg/s3`、`aim_sdk_callback` | `internal/third` + `pkg/api`、`pkg/sdk_params_callback` | 目录实查 |

旧文档还漏了两个硬约束：`msgIncr` 是 `validate:"required"`（每帧必填），`operationID` 在 HTTP POST 上也必填。

## 13. Rust 迁移的硬约束

1. 从**同一份 `.proto`** 用 `prost-build` 生成，禁止手写结构体或改字段名。
2. 字段编号逐位对齐，13 空缺保持空缺。
3. 先实现"握手 → 1003 发消息 → 1002 拉消息 → 2001 收推送"四件事，再扩展。
4. 心跳：客户端主动发 ping，间隔 20–25s；读超时设 35s（服务端 30s 会断）。
5. **单帧 ≤ 1 MiB**（与服务端 `maxMessageSize` 一致）；发送前先算压缩后长度，超限直接报错，不要等连接被 close 1009 掐断。
6. `msgIncr` 每帧必填且回填匹配，格式自定，唯一即可。
7. 断线重连必须带 Seq 补齐，且水位只能前进。
8. 不要做客户端 Seq 分配，那是服务端职责。
9. 客户端重试必须复用 `clientMsgID`。

依赖建议：`tokio-tungstenite`、`prost`、`base64`、`flate2`（gzip）。

## 14. 禁止事项

| 禁止 | 原因 |
| --- | --- |
| 为文档方便改字段名/编号 | 破坏 wire 兼容 |
| 客户端自行拼 `conversationID` 当权威值 | 规则可能变 |
| 普通用户走 HTTP `send_msg` | 该接口要管理员令牌 |
| 假设服务端会补发离线消息 | 实现上不存在 |
| 用 `errMsg` 文本判断错误 | 必须用 `errCode` |
| 把 `maxMessageSize` 写成 51200 或其它与两端不一致的值 | 两端都必须是 1 MiB，否则超限帧会被服务端 close 1009 掐断 |
| 要求 Seq 连续 | 块预分配决定了会有空洞 |

## 15. 变更流程

1. 改 `.proto` 先在 `aim-core-sdk` 或 `aim-server` 落一份，另一仓库同步复制；
2. 两个仓库各自 `protoc` 生成，提交信息互相引用；
3. 只允许追加字段，禁止改编号、禁止改错误码数值；
4. 同步更新本文件的字段表与矩阵；
5. 联合测试通过后才可标记"已验证"。

## 16. Web 客户端契约清单（2026-12-15 实测）

`aim-web-demo` 除了登录（Token Broker）和私聊（WS）之外全部走 HTTP，任何一个字段名或取值不对，页面上就表现为"这个功能报错"。以下 9 条是逐个接口对过源码 + 实测确认的，接入其它前端时照抄即可：

| 接口 | 必须这样传 | 传错的后果 |
| --- | --- | --- |
| `/conversation/get_sorted_conversation_list` | `userID` + `pagination` | 缺 `userID` → 1001 ArgsError；空用户必须返回 0 条而不是 1004 |
| `/msg/search_msg` | 只传 `conversationID`（`si_`/`sg_` 前缀），服务端按 `$` 解析单聊双方与会话类型 | 传 `sessionType` 或空条件 → 1001；非成员 → 1002（服务端已做会话成员校验） |
| `/friend/get_friend_apply_list` | `userID` + `pagination`，读 `FriendRequests`（首字母大写） | 读小写 `friendRequests` → 列表永远空；该接口是"别人申请我"（ApplyTo） |
| `/friend/add_friend` | `fromUserID` + `toUserID` + `reqMsg` | 缺 `fromUserID` → 1001 |
| `/friend/add_friend_response` | `fromUserID` + `toUserID` + `handleResult=1` | 路由写成 `accept_friend` → 404 |
| `/group/create_group` | `ownerUserID` + `memberUserIDs` + `groupInfo.groupType=2` | `groupType` 非 2 → 服务端拒绝；缺 `ownerUserID` → 1001 |
| `/group/set_group_info` | `groupInfoForSet`（不是 `groupInfo`） | 字段名错 → "GroupInfoForSets is empty" |
| `/group/get_joined_group_list` | `fromUserID` + `pagination` | 缺 `fromUserID` → 1001 |
| WS 1003 发消息 | 群聊 `sessionType=3`（ReadGroupChatType），单聊 `sessionType=1` | 用 2（WriteGroupChatType）→ 服务端 unknown sessionType 拒收 |

群角色等级以协议常量为准：`GroupOwner=100`、`GroupAdmin=60`、`GroupOrdinaryUsers=20`。`get_joined_group_list` 返回的 `GroupInfo` **不含** `roleLevel`，要展示"群主/管理员"必须再查 `/group/get_group_member_list`。

同批修掉的存储层问题（都会以 500 形式冒到前端）：

| 位置 | 问题 | 影响 |
| --- | --- | --- |
| `pg/friend.go` `FindFriendUserIDs` | SQL 里有 `$1` 但没传参 | 所有好友接口 500 `expected 1 arguments, got 0` |
| `pg/group_member.go` `TakeOwner` | 还在按 MongoDB 时代的 `role_level=2` 过滤 | 群主永远查不到 → `ErrRecordNotFound` |
| `pg/group_member.go` `FindUserManagedGroupID` | `role_level in (1,2)` | "我管理的群"永远为空 |
| `pkg/apistruct` `GroupAddMemberInfo` | 校验标签写成 `oneof= 1 3` | 与 20/60/100 不符，绑定时误拒 |

## 17. 相关文档

- 端到端时序：[MESSAGE_FLOW](MESSAGE_FLOW.md)
- WS 细节：[WEBSOCKET_PROTOCOL](WEBSOCKET_PROTOCOL.md)
- HTTP 细节：[HTTP_PROTOCOL](HTTP_PROTOCOL.md)
- Seq 与幂等：[SEQ_AND_IDEMPOTENCY](SEQ_AND_IDEMPOTENCY.md)
- 消息类型：[MESSAGE_TYPES](MESSAGE_TYPES.md)
- 字段含义：[MESSAGE_FORMAT](MESSAGE_FORMAT.md)