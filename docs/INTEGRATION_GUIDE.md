# AIM Server 对接文档

面向客户端/业务系统接入方。内容覆盖接入时序、消息语义、媒体与群组流程、重试与错误处理、自测清单。接口字段细节见 `docs/API_REFERENCE.md`。

## 1. 接入模型

| 通道 | 用途 | 地址 |
| --- | --- | --- |
| HTTP API | 注册、取 token、拉历史、管理类操作、媒体上传参数 | `http(s)://<api-host>:10002` |
| WebSocket | 登录保持、实时收发、在线推送、信令 | `ws(s)://<gateway-host>:10001` |

推荐形态：客户端持有用户 token → 建立 WS → 通过 WS 发消息与收推送；HTTP 用于首屏拉取、离线补齐、管理操作与媒体。也可以用 HTTP `/msg/send_msg` 发送（仅管理员 token 可用，通常用于服务端推送业务消息）。

## 2. 接入前置条件

1. 业务侧已拿到 `share.yml#secret`，用于服务端调用 `/auth/get_admin_token` 与 `/user/user_register`。**secret 只允许存在于业务服务端，绝不能下发到客户端**。
2. 用户 ID 由业务系统生成并保证全局唯一、稳定（不要用手机号明文或会变的昵称）。
3. 客户端与服务端时钟均需 NTP 同步（误差 < 1 分钟）。

## 3. 标准接入时序

```
业务服务端                      AIM Server                    客户端
   |-- get_admin_token ------------->|                          |
   |-- user_register ---------------->|                          |
   |-- get_user_token(platformID) --->|                          |
   |<---------- token ----------------|                          |
   |--------------------------- 下发 token -------------------->|
   |                                 |<--- WS 连接(sendID/token) |
   |                                 |--- 连接成功 ------------->|
   |                                 |<--- 1001 GetNewestSeq ----|
   |                                 |<--- 1002 PullMsgBySeqList |
   |                                 |--- 历史消息 ------------->|
   |                                 |<--- 1003 SendMsg ---------|
   |                                 |--- 2001 PushMsg --------->|
```

关键规则：

1. `get_user_token` 每个 `userID + platformID` 只保留一个有效 token，重复获取会让旧 token 失效（旧连接被踢，`2002`）。
2. 首次登录必须先用 1001 取会话 `maxSeq`，再用 1002 拉 `[hasReadSeq+1, maxSeq]`，否则会漏消息。
3. 重连后同样要补拉，不能只依赖推送。

## 4. 消息语义

### 4.1 ClientMsgID 与幂等

- `clientMsgID` 由客户端生成，必须全局唯一（推荐 `设备ID-时间戳-随机数`）。
- 服务端以 `(conversationID, sendID, clientMsgID)` 为唯一键做幂等：**同一 key 重复提交只会落一条消息**，返回相同 `serverMsgID`。
- 因此：**网络超时后的重试必须复用同一个 `clientMsgID`**；用户主动重发新消息则必须生成新 ID。混用会导致"消息看起来丢了"或"重复消息"。
- 幂等表长期保留，客户端不要依赖"过一段时间后同一 ID 能再发一次"。

### 4.2 Seq 与排序

- 每个会话的 `seq` 由服务端连续分配（单聊、群聊各自独立），客户端按 `seq` 升序展示与去重，**不要用 `sendTime` 排序**（多端/离线补拉时 `sendTime` 可能相同或乱序）。
- `serverMsgID` 在发送成功后返回；发送请求超时但实际已落库时，可通过再次用同一 `clientMsgID` 发送拿回 `serverMsgID`。
- 撤回消息会以 `contentType=111` 的新消息形式下发，客户端按 `revokeMsgClientID` 替换原消息展示。

### 4.3 发送流程图（含失败处理）

```
生成 clientMsgID → WS 1003 发送
   ├─ 收到 errCode=0 → 记录 serverMsgID，消息进入"已发送"
   ├─ 超时/网络错误 → 用同一 clientMsgID 重试（指数退避，最多 N 次）
   ├─ errCode=1001/1004 → 参数或对象错误，不要盲重试
   └─ errCode=1506（token 被踢）→ 重新取 token + 重连，再重试一次
```

`isOnlineOnly=true` 的消息不落离线存储：对方不在线即丢失，仅适用于"正在输入"、信令等场景。

### 4.4 未读数

服务端不维护未读计数。客户端基于 `maxSeq - hasReadSeq` 计算，`hasReadSeq` 通过 1006 或 `/msg/get_conversations_has_read_and_max_seq` 获取，上报已读通过 1007/`/msg/mark_conversation_as_read`。

## 5. 多端与离线

- 同一用户多个平台可同时在线（每个 `platformID` 一条连接），消息按平台全部 fanout；同平台重连会踢掉旧连接。
- 用户离线时消息写入 PG 与 Redis Seq，重新上线后按 1002 补齐。
- 客户端应对"推送 seq 不连续"有兜底：收到 `2001` 后发现 `seq > 本地max+1`，立即用 1002 补拉缺口。
- 群聊成员离线后上线，通过群会话 `sg_<groupID>` 的 `maxSeq` 判断是否补拉（不要只看单聊会话）。
- 会话 ID 规则见 `docs/AIM_ID_STANDARD.md`：单聊 `si_<小ID>$<大ID>`、群聊 `sg_<groupID>`（`group_id` 自带 `g_` 前缀）；解析单聊对端只能按 `$` 切分，禁止按 `_` 盲切。

## 6. 媒体消息

1. 小文件：`/object/initiate_form_data` 取直传参数 → 直传 RustFS → `/object/complete_form_data` 登记 → 发送 `contentType=102/105` 消息，`content` 里放返回的 URL。
2. 大文件：`/object/initiate_multipart_upload` → 分片签名 `/object/auth_sign` → 逐片直传 → `/object/complete_multipart_upload`。
3. 下载：`publicRead=false` 时必须走 `/object/access_url` 或预签名 URL；不要把桶地址直接硬编码到客户端（切换 endpoint 会失效）。
4. 消息体只放元数据与 URL，**禁止**把文件二进制塞进消息 content；WS 包上限默认 4KB。

## 7. 群组

- 建群由业务服务端调用 `/group/create_group`（管理员 token），`groupType=2` 为工作群。
- 群消息 `sessionType=2/3`，必须带 `groupID`；`contentType=106` 的 At 消息需要 `atUserList`，客户端据 `isAtSelf` 高亮提醒。
- 入群申请、踢人、禁言等操作为管理侧接口；客户端"退群"后本地应删除会话，服务端不再为其分配该群新消息。
- 群资料与成员变更通过 `/group/get_incremental_*` 增量同步，客户端应保存版本号（`version`），不要全量轮询。

## 8. 好友与黑名单

- 好友关系是双向冗余存储：`add_friend` 需要对方 `add_friend_response` 同意后才双向可见。
- 黑名单只影响发送方向（`blacklist` 表按 owner→block 关系），被拉黑方发送会失败，客户端应提示"对方已拒收"而不是"网络错误"。
- 好友/黑名单变更同样提供增量接口，客户端按版本号增量拉取。

## 9. 错误处理与重试矩阵

| 场景 | errCode | 是否重试 | 处理 |
| --- | --- | --- | --- |
| 参数错误 | 1001 | 否 | 修正请求体 |
| 无权限 | 1002 | 否 | 检查 token 角色（管理员接口） |
| 记录不存在 | 1004 / 1101 / 1201 | 否 | 对象未创建或已删除 |
| 群已存在 | 1202 | 否 | 换 groupID |
| 不在群 / 群已解散 | 1203 / 1204 | 否 | 刷新群状态 |
| Token 失效/被踢 | 1501 / 1506 / 1507 | 一次 | 重新取 token + 重连 |
| 服务内部错误 | 500 / 90002 | 是（退避） | 记录 operationID 报运维 |
| 网络超时 | - | 是（同 clientMsgID） | 指数退避，上限 3-5 次 |

重试必须携带原 `operationID` 与 `clientMsgID`，便于服务端日志串联与幂等命中。

## 10. 安全要求

1. token 存于安全存储（Keychain/Keystore），不要写日志、不要拼进 URL 之外的明文文件。
2. WS 连接参数含 token，若经由代理，需确认代理不记录完整 query。
3. 客户端禁止持有 `share.yml#secret`；所有管理员级操作由业务服务端代理。
4. 生产使用 `wss://` 与 `https://`，并在网关前配置 TLS 终止与连接数上限。
5. 收到 `2002 KickOnlineMsg` 必须停止本地发送队列，重新取 token 后再恢复，否则会持续收到 1506。

## 11. 性能与限制清单

| 项 | 限制 | 建议 |
| --- | --- | --- |
| WS 单帧大小 | 默认 4KB | 大内容走对象存储 |
| 单网关连接数 | `websocketMaxConnNum`（默认 10 万） | 按用户量水平扩容网关实例 |
| 批量发送 | `batch_send_msg` 单次 `recvIDs` 建议 ≤ 1000 | 超出分批 |
| 历史拉取 | 单次 `endSeq-beginSeq` 建议 ≤ 100 | 大区间分页 |
| 分页查询 | `count` 建议 ≤ 100 | 超量导致慢查询 |
| 消息检索 | `search_msg` 支持会话/发送者/类型/时间过滤 | 避免全表扫描式查询 |

## 12. 联调自测清单

1. 注册 2 个用户，取 token，两个平台（如 Web + Android）同时在线。
2. A 发 B：B 在线收到 2001；B 离线时 A 发送，B 上线后 1002 能拉到。
3. 同一 `clientMsgID` 连续发送 3 次：只产生 1 条消息、返回同一 `serverMsgID`。
4. 断网 10 秒后重连：1001/1002 补齐期间消息不丢、不重复。
5. 发送图片：上传成功 → 对端能打开 URL；`publicRead=false` 时用 `/object/access_url` 验证。
6. 建群 3 人，群发后在线成员都收到；踢出 1 人后该成员不再收到该群消息。
7. 已读上报后重新登录，`hasReadSeq` 保持正确，未读数随之减少。
8. 同平台二次登录：旧连接收到 2002，新连接工作正常。
9. 强制下线（管理员 `/auth/force_logout`）后，客户端收到 1506 并能自动恢复。
10. 检查服务端 `messages` 行数 = `distinct server_msg_id`，`msg_idempotency` 中目标消息 `status='PERSISTED'`。

## 13. 常见对接陷阱

1. **重试换新 clientMsgID**：造成重复消息，是最常见问题。
2. **用 sendTime 排序/去重**：多端与离线补拉会乱序，必须用 seq。
3. **只依赖推送**：推送不是持久化保证；上线/重连必须补拉。
4. **忽略 lastMinSeq**：1002 返回的 `lastMinSeq` 用于判断是否还能继续向前拉，忽略会在清空会话后拉到空区间。
5. **把 HTTP 发送当通用能力**：`/msg/send_msg` 需要管理员 token，客户端应走 WS 1003。
6. **硬编码桶域名**：私有桶 + 预签名会过期，必须每次取 `access_url`。
7. **同平台多开**：会互相踢下线，测试时用不同 `platformID`。
8. **时间戳用秒**：所有时间字段是毫秒，秒级会导致排序与签名异常。
