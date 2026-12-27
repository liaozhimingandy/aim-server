# AIM Server 接口文档

本文档描述 AIM Server 对外暴露的两类接口：HTTP API（`aim-api`，默认 10002）与 WebSocket 长连接（`aim-msggateway`，默认 10001）。协议字段与 RPC 服务一一对应，生成自 `third_party/aim-protocol`。

## 1. 通用约定

### 1.1 请求

- 方法：除 `/third/prometheus`、`/object/*`（GET 下载重定向）外，全部为 `POST`。
- 编码：`Content-Type: application/json`，请求体为 JSON。
- 认证：请求头 `token: <token>`。仅 `/auth/get_admin_token`、`/auth/parse_token` 在白名单内免 token。
- 幂等标识：业务请求建议携带 `operationID`（SDK 自动生成），用于日志串联。

### 1.2 响应包裹

```json
{
  "errCode": 0,
  "errMsg": "",
  "errDlt": "",
  "data": { }
}
```

- `errCode=0` 表示成功，`data` 为业务数据；非 0 时 `errMsg` 为英文错误名，`errDlt` 为详细堆栈/上下文（生产建议关闭详细返回）。
- `data` 省略时表示无返回体。

### 1.3 错误码

| 码 | 名称 | 含义 |
| --- | --- | --- |
| 0 | NoError | 成功 |
| 500 | ServerInternalError | 服务内部错误 |
| 1001 | ArgsError | 参数错误 |
| 1002 | NoPermissionError | 权限不足 |
| 1003 | DuplicateKeyError | 唯一键冲突 |
| 1004 | RecordNotFoundError | 记录不存在 |
| 1101 | UserIDNotFoundError | 用户不存在 |
| 1102 | RegisteredAlreadyError | 用户已注册 |
| 1201 | GroupIDNotFoundError | 群不存在 |
| 1202 | GroupIDExisted | 群 ID 已存在 |
| 1203 | NotInGroupYetError | 不在群内 |
| 1204 | DismissedAlreadyError | 群已解散 |
| 1301 | CanNotAddYourselfError | 不能添加自己为好友 |
| 1304 | RelationshipAlreadyError | 已是好友关系 |
| 1501-1507 | Token* | Token 过期/非法/格式错误/未生效/未知/被踢/不存在 |
| 1602 | ConnArgsErr | 长连接参数错误 |
| 90002 | DatabaseError | 数据库错误 |
| 90007 | DataError | 数据错误 |

## 2. 认证接口

### 2.1 获取管理员 Token

`POST /auth/get_admin_token`

```json
{ "secret": "<share.yml secret>", "userID": "imAdmin" }
```

```json
{ "errCode": 0, "data": { "token": "eyJhbGciOi...", "expireTimeSeconds": 7776000 } }
```

`secret` 来自 `share.yml`，`userID` 必须是 `imAdminUserID` 配置的管理员账号。管理员 token 用于调用仅管理员可用的接口（如 `/msg/send_msg`、`/user/user_register`）。

### 2.2 获取用户 Token

`POST /auth/get_user_token`（需管理员 token）

```json
{ "platformID": 5, "userID": "u_a" }
```

返回同 2.1。`platformID` 取值：1 iOS、2 Android、3 Windows、4 macOS、5 Web、6 小程序、7 Linux、8 Android Pad、9 iOS Pad、10 管理端。

### 2.3 校验 Token

`POST /auth/parse_token`（白名单，无需 token 头）

```json
{ "token": "eyJhbGciOi..." }
```

```json
{ "errCode": 0, "data": { "userID": "u_a", "platformID": 5, "expireTimeSeconds": 1804774560 } }
```

### 2.4 强制下线

`POST /auth/force_logout`

```json
{ "userID": "u_a", "platformID": 5 }
```

## 3. 用户接口

### 3.1 注册用户

`POST /user/user_register`（需管理员 token）

```json
{ "users": [ { "userID": "u_a", "nickname": "Alice", "faceURL": "https://...", "ex": "" } ] }
```

### 3.2 获取用户公开信息

`POST /user/get_users_info`

```json
{ "userIDs": [ "u_a", "u_b" ] }
```

返回 `usersInfo` 数组，字段含 `userID`、`nickname`、`faceURL`、`createTime` 等。

### 3.3 其他用户接口（摘要）

| 路径 | 作用 |
| --- | --- |
| `/user/update_user_info` / `/user/update_user_info_ex` | 更新资料（`_ex` 支持批量字段） |
| `/user/set_global_msg_recv_opt` | 设置全局消息接收选项 |
| `/user/get_all_users_uid` | 列出全部用户 ID |
| `/user/account_check` | 账号存在性校验 |
| `/user/get_users` | 分页获取用户 |
| `/user/get_users_online_status` | 在线状态 |
| `/user/get_users_online_token_detail` | 在线 token 明细 |
| `/user/subscribe_users_status` | 订阅用户状态变更 |
| `/user/get_users_status` / `/user/get_subscribe_users_status` | 查询状态/订阅结果 |
| `/user/process_user_command_add|delete|update|get|get_all` | 用户命令（好友/群增量能力底层） |
| `/user/add_notification_account` / `update_notification_account` / `search_notification_account` | 通知账号管理 |

## 4. 好友接口

| 路径 | 作用 |
| --- | --- |
| `/friend/add_friend` | 发起好友申请 |
| `/friend/add_friend_response` | 处理好友申请 |
| `/friend/delete_friend` | 删除好友 |
| `/friend/get_friend_list` | 好友列表 |
| `/friend/get_friend_apply_list` / `/friend/get_self_friend_apply_list` / `/friend/get_designated_friend_apply` | 申请列表查询 |
| `/friend/set_friend_remark` | 设置备注 |
| `/friend/add_black` / `/friend/remove_black` | 加入/移出黑名单 |
| `/friend/get_black_list` / `/friend/get_specified_blacks` / `/friend/get_incremental_blacks` | 黑名单查询/增量 |
| `/friend/import_friend` | 批量导入好友 |
| `/friend/is_friend` / `/friend/get_friend_id` | 关系判定与 ID 查询 |
| `/friend/get_specified_friends_info` / `/friend/update_friends` | 指定好友信息 / 批量更新 |
| `/friend/get_incremental_friends` / `/friend/get_full_friend_user_ids` | 增量好友 / 全量 ID |
| `/friend/get_self_unhandled_apply_count` | 未处理申请数 |

### 4.1 发起好友申请

```json
POST /friend/add_friend
{ "toUserID": "u_b", "reqMsg": "hi", "ex": "" }
```

### 4.2 处理好友申请

```json
POST /friend/add_friend_response
{ "fromUserID": "u_a", "handleResult": 1 }
```

`handleResult`：1 同意，-1 拒绝。

## 5. 群组接口

| 路径 | 作用 |
| --- | --- |
| `/group/create_group` | 建群 |
| `/group/set_group_info` / `/group/set_group_info_ex` | 修改群资料 |
| `/group/join_group` | 申请/加入群 |
| `/group/quit_group` | 退群 |
| `/group/group_application_response` | 处理入群申请 |
| `/group/transfer_group` | 转让群主 |
| `/group/get_recv_group_applicationList` / `get_user_req_group_applicationList` / `get_group_users_req_application_list` / `get_specified_user_group_request_info` | 入群申请查询 |
| `/group/get_groups_info` | 群资料 |
| `/group/kick_group` | 踢人 |
| `/group/get_group_members_info` / `get_group_member_list` | 成员信息/列表 |
| `/group/invite_user_to_group` | 邀请入群 |
| `/group/get_joined_group_list` | 已加入的群 |
| `/group/dismiss_group` | 解散群 |
| `/group/mute_group_member` / `cancel_mute_group_member` | 成员禁言 |
| `/group/mute_group` / `cancel_mute_group` | 全员禁言 |
| `/group/set_group_member_info` | 修改成员信息（昵称等） |
| `/group/get_group_abstract_info` | 群概要 |
| `/group/get_groups` | 分页群列表 |
| `/group/get_group_member_user_id` / `get_full_group_member_user_ids` | 成员 ID |
| `/group/get_incremental_join_groups` / `get_incremental_group_members` / `get_incremental_group_members_batch` | 增量同步 |
| `/group/get_full_join_group_ids` | 全量已加入群 ID |
| `/group/get_group_application_unhandled_count` | 未处理入群申请数 |

### 5.1 建群

```json
POST /group/create_group
{
  "groupName": "g_p06",
  "groupID": "g_p06",
  "notification": "",
  "introduction": "",
  "faceURL": "",
  "ownerUserID": "u_a",
  "memberUserIDs": [ "u_b", "u_c" ],
  "groupType": 2
}
```

`groupType`：0 普通群，2 工作群。返回 `{ "groupID": "g_p06" }`。`groupID` 重复返回 `1202`。

### 5.2 群成员信息

```json
POST /group/get_group_member_list
{ "groupID": "g_p06", "filter": 0, "offset": 0, "count": 20 }
```

## 6. 消息接口

### 6.1 发送单聊消息

`POST /msg/send_msg`（需管理员 token）

```json
{
  "recvID": "u_b",
  "sendID": "u_a",
  "senderPlatformID": 5,
  "sessionType": 1,
  "contentType": 101,
  "content": { "content": "hello" },
  "clientMsgID": "c-20261211-001",
  "sendTime": 1797000000000,
  "notOfflinePush": false,
  "isOnlineOnly": false,
  "offlinePushInfo": { "title": "新消息", "desc": "hello" },
  "ex": ""
}
```

返回 `{ "serverMsgID": "...", "clientMsgID": "...", "sendTime": 1797000000000 }`。

关键字段：

| 字段 | 说明 |
| --- | --- |
| `sessionType` | 1 单聊、2/3 群聊（写/读）、4 通知 |
| `contentType` | 见 6.6 |
| `content` | 与 `contentType` 对应的结构体 |
| `clientMsgID` | 客户端生成，**同一会话+发送者+clientMsgID 幂等**，重试必须复用 |
| `isOnlineOnly` | 为真时不写离线存储，仅在线投递 |
| `notOfflinePush` | 为真时不触发离线推送 |

### 6.2 批量发送

`POST /msg/batch_send_msg`（需管理员 token）

```json
{
  "sendID": "imAdmin",
  "senderPlatformID": 10,
  "sessionType": 1,
  "contentType": 101,
  "content": { "content": "broadcast" },
  "recvIDs": [ "u_a", "u_b" ],
  "isSendAll": false
}
```

返回 `{ "results": [ { "serverMsgID": "", "clientMsgID": "", "sendTime": 0, "recvID": "u_a" } ], "failedUserIDs": [] }`。

### 6.3 获取最大 Seq

`POST /msg/newest_seq`

```json
{ "conversationIDs": [ "si_u_a$u_b", "sg_g_p06" ] }
```

```json
{ "seqs": { "si_u_a$u_b": 42, "sg_g_p06": 7 } }
```

会话 ID 规则（AIM ID Standard 1.1）：单聊 `si_<小ID>$<大ID>`（按字典序），群聊 `sg_<groupID>`，单聊通知 `sn_<a>$<b>`，通知 `n_<a>$<b>`。详见 `docs/AIM_ID_STANDARD.md`。

### 6.4 按 Seq 拉取消息

`POST /msg/pull_msg_by_seq`

```json
{
  "userID": "u_b",
  "conversationID": "si_u_a$u_b",
  "beginSeq": 1,
  "endSeq": 42,
  "order": 0
}
```

返回 `msgs`（消息数组，含 `serverMsgID`、`clientMsgID`、`seq`、`sendTime`、`contentType`、`content`、`isRead`）与 `lastMinSeq`。`order=0` 升序，`1` 降序。

### 6.5 已读与未读

| 路径 | 作用 |
| --- | --- |
| `/msg/mark_conversation_as_read` | 会话整体已读（推荐，客户端用 `hasReadSeq` 推导未读数） |
| `/msg/mark_msgs_as_read` | 按消息 ID 标记已读 |
| `/msg/get_conversations_has_read_and_max_seq` | 批量获取 `hasReadSeq` / `maxSeq` |
| `/msg/set_conversation_has_read_seq` | 直接设置已读 Seq |

```json
POST /msg/get_conversations_has_read_and_max_seq
{ "userID": "u_a", "conversationIDs": [ "si_u_a$u_b" ] }
```

```json
{ "conversationMaxReadSeq": { "si_u_a$u_b": { "maxSeq": 42, "hasReadSeq": 40 } } }
```

未读数由客户端用 `maxSeq - hasReadSeq` 计算，服务端不维护未读计数。

### 6.6 内容类型

| contentType | 名称 | content 结构 |
| --- | --- | --- |
| 101 | Text | `{ "content": "文本" }` |
| 102 | Picture | `{ "sourcePicture": {...}, "bigPicture": {...}, "snapshotPicture": {...} }`，每项含 `uuid/type/size/width/height/url` |
| 103 | Voice | `{ "uuid": "", "sourceUrl": "", "dataSize": 0, "duration": 1 }` |
| 104 | Video | `{ "videoUrl": "", "videoType": "", "videoSize": 0, "duration": 0, "snapshotUrl": "", "snapshotWidth": 0, "snapshotHeight": 0 }` |
| 105 | File | `{ "uuid": "", "sourceUrl": "", "fileName": "", "fileSize": 0 }` |
| 106 | AtText | `{ "text": "", "atUserList": ["u_b"], "isAtSelf": false }` |
| 109 | Location | `{ "description": "", "longitude": 0, "latitude": 0 }` |
| 110 | Custom | `{ "data": "", "description": "", "extension": "" }` |
| 111 | Revoke | `{ "revokeMsgClientID": "" }` |
| 117/118 | AdvancedText / MarkdownText | 富文本与 Markdown |
| 203 | CustomNotification | 系统通知 |

### 6.7 其他消息接口

| 路径 | 作用 |
| --- | --- |
| `/msg/search_msg` | 按会话/发送者/类型/时间检索 |
| `/msg/revoke_msg` | 撤回消息 |
| `/msg/clear_conversation_msg` / `/msg/user_clear_all_msg` | 清空会话/全部消息 |
| `/msg/delete_msgs` / `/msg/delete_msg_physical` / `/msg/delete_msg_phsical_by_seq` | 逻辑/物理删除 |
| `/msg/send_business_notification` | 业务通知 |
| `/msg/check_msg_is_send_success` | 查询发送结果 |
| `/msg/get_server_time` | 服务端时间戳 |

## 7. 会话接口

| 路径 | 作用 |
| --- | --- |
| `/conversation/get_sorted_conversation_list` | 排序会话列表（含未读、置顶、免打扰） |
| `/conversation/get_all_conversations` / `get_conversations` / `get_conversation` | 会话查询 |
| `/conversation/set_conversations` | 批量写入会话（服务端维护） |
| `/conversation/get_conversation_offline_push_user_ids` | 会话离线推送对象 |
| `/conversation/get_full_conversation_ids` | 用户全量会话 ID |
| `/conversation/get_incremental_conversations` | 增量会话 |
| `/conversation/get_owner_conversation` | 会话归属 |
| `/conversation/get_not_notify_conversation_ids` | 免打扰会话 |
| `/conversation/get_pinned_conversation_ids` | 置顶会话 |

## 8. 对象存储接口

上传采用"先取直传参数 → 客户端直传 → 回填完成"的模式：

| 路径 | 作用 |
| --- | --- |
| `/object/part_limit` | 分片大小上限 |
| `/object/part_size` | 计算分片数 |
| `/object/initiate_multipart_upload` | 初始化分片上传 |
| `/object/auth_sign` | 获取分片上传签名 |
| `/object/complete_multipart_upload` | 完成分片上传 |
| `/object/initiate_form_data` | 获取表单直传参数（小文件） |
| `/object/complete_form_data` | 确认表单直传完成 |
| `/object/access_url` | 获取对象访问 URL（私有桶返回预签名地址） |
| `GET /object/*name` | 对象重定向下载 |

示例：

```json
POST /object/initiate_form_data
{ "hash": "md5-or-sha", "size": 102400, "partSize": 0, "maxParts": 0,
  "cause": "user_avatar", "name": "a.png", "contentType": "image/png" }
```

返回含 `url` 与 `formData`（含签名），客户端按表单字段直传 RustFS，成功后调用 `/object/complete_form_data` 登记对象元数据。

## 9. 其他接口

| 路径 | 作用 |
| --- | --- |
| `POST /third/fcm_update_token` | 更新 FCM token |
| `POST /third/set_app_badge` | 设置应用角标 |
| `POST /third/logs/upload` / `delete` / `search` | 客户端日志 |
| `GET /third/prometheus` | Prometheus 页面跳转 |
| `POST /statistics/user/register` / `user/active` / `group/create` / `group/active` | 统计 |
| `POST /jssdk/get_conversations` / `get_active_conversations` | 小程序/网页端会话 |

## 10. QR 邀请接口

QR 邀请凭证由独立 RPC 服务 `aim-rpc-qr`（服务名 `qr`，默认 gRPC 端口 10340）提供，网关提供 `/qr/*` HTTP 接口。模块详情、数据表与并发语义见 [`internal/rpc/qr/README.md`](../internal/rpc/qr/README.md)。

### 10.1 接口一览

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/qr/friend/create` | 创建/复用当前登录用户的个人好友邀请 |
| POST | `/qr/friend/refresh` | 撤销旧个人邀请并生成新 Token |
| POST | `/qr/group/create` | 创建群邀请（仅群主/管理员） |
| POST | `/qr/resolve` | 解析 Token/邀请 URI，返回目标公开资料 |
| POST | `/qr/friend/accept` | 接受好友邀请并走好友申请流程 |
| POST | `/qr/group/accept` | 接受群邀请（直接入群或进入审核） |
| POST | `/qr/revoke` | 撤销本人创建的邀请凭证 |
| GET | `/qr/list` | 分页查询本人创建的邀请凭证 |

鉴权与请求头：

- POST 接口需要 `token` 与 `operationID` 请求头（网关全局校验）。
- `GET /qr/list` 需要 `token` 请求头；`operationID` 可省略，由网关自动生成。
- 除 `GET /qr/list` 外，POST 请求体均使用 JSON。响应采用统一的 `errCode / errMsg / errDlt / data` 包装。

### 10.2 创建与刷新

个人邀请：`POST /qr/friend/create`，请求体为空或 `{}`。返回：

```json
{
  "token": "43-character-base64url-token",
  "uri": "/invite/43-character-base64url-token",
  "invite": {
    "id": 12,
    "invite_type": 1,
    "creator_user_id": "u_a",
    "target_id": "u_a",
    "expire_at": 0,
    "usage_limit": 0,
    "usage_count": 0,
    "approval_required": false,
    "status": 1,
    "created_at": 1797930000000,
    "updated_at": 1797930000000
  },
  "reused": true
}
```

- 个人邀请默认永不过期、不限次数、无需审核；有效邀请存在时复用同一 Token，服务重启后会撤销旧邀请并轮换新 Token（`revoked_old`）。
- 刷新接口 `POST /qr/friend/refresh` 总是撤销旧个人邀请并返回新 Token。

群邀请：`POST /qr/group/create`：

```json
{
  "group_id": "g_1001",
  "expire_at": 1797933600000,
  "expire_seconds": 0,
  "usage_limit": 20,
  "approval_required": false
}
```

`expire_at`（绝对毫秒时间戳）与 `expire_seconds`（相对秒数）不能同时设置；`usage_limit=0` 表示不限次数；创建者必须是群主或管理员；`approval_required=true` 时，即使群设置为直接入群也会强制进入审核流程。

### 10.3 解析与接受

解析：`POST /qr/resolve`：

```json
{ "token": "<token 或 /invite/{token} 链接>" }
```

也接受字段名 `uri`。返回 `invite_type`、`approval_required`、`expire_at`、`usage_limit`、`remaining_uses`（不限次数为 `-1`），以及目标公开资料 `user`（好友邀请）或 `group`（群邀请）。

接受好友邀请：`POST /qr/friend/accept`：

```json
{ "token": "<token 或 uri>", "req_msg": "你好", "ex": "" }
```

返回 `{"status":"applied","target_user_id":"u_a","need_approval":true}`。接口校验不能添加自己、已是好友、被拉黑、已有待处理申请，然后调用既有好友申请服务发起申请。

接受群邀请：`POST /qr/group/accept`：

```json
{ "token": "<token 或 uri>", "req_msg": "申请入群", "ex": "" }
```

返回 `status` 为 `joined` 或 `pending_approval`，同时返回 `group_id`、`need_approval`。接口校验群未解散、不是群成员、未被群封禁、成员数未达上限（默认 500，`AIM_QR_MAX_GROUP_MEMBERS` 可调）。

### 10.4 撤销与列表

撤销：`POST /qr/revoke`，请求体 `{"id":12}`（兼容 `invite_id`），只能撤销本人创建的邀请，返回 `{"revoked":true}`。

列表：`GET /qr/list?page=1&page_size=20&invite_type=1&status=1`。

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `page` | `1` | 页码 |
| `page_size` | `20` | 每页数量，最大 100 |
| `invite_type` | 不限 | `1` 好友 / `2` 群组 |
| `status` | 不限 | `1` active / `2` revoked / `3` expired / `4` exhausted |

返回 `{"total": 1, "list": [ ... ]}`，列表项不包含 `code_hash` 等敏感字段。

### 10.5 QR 错误码

| 错误码 | 错误名 | 说明 |
| --- | --- | --- |
| `1901` | `InviteNotFound` | 邀请不存在 |
| `1902` | `InviteExpired` | 邀请已过期 |
| `1903` | `InviteRevoked` | 邀请已撤销 |
| `1904` | `InviteExhausted` | 使用次数已耗尽 |
| `1905` | `InviteNoPermission` | 无权限创建群邀请或撤销邀请 |
| `1906` | `InviteTargetNotFound` | 目标好友/群不存在 |
| `1907` | `FriendRequestExists` | 已有待处理好友申请 |
| `1908` | `GroupMemberExists` | 已是群成员 |
| `1909` | `GroupFull` | 群成员达到上限 |
| `1910` | `GroupMemberBanned` | 用户被群封禁 |

其余业务错误复用既有错误码（`1001` 参数/Token 非法、`1301` 不能添加自己、`1302` 被拉黑、`1304` 已是好友、`1204` 群已解散等）。
## 11. WebSocket 长连接

### 11.1 建立连接

```
ws://<gateway>:10001/?sendID=<userID>&platformID=5&token=<token>&operationID=<uuid>&compression=gzip&sdkType=js&isMsgResp=1
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `sendID` | 是 | 登录用户 ID（注意字段名是 `sendID` 而非 `userID`） |
| `platformID` | 是 | 平台编号，见 2.2 |
| `token` | 是 | 用户 token，连接时校验 |
| `operationID` | 否 | 本次连接标识 |
| `compression` | 否 | `gzip` 时启用压缩 |
| `sdkType` | 否 | `go` 使用 gob 编码，其它（`js` 等）使用 JSON |
| `isMsgResp` | 否 | `1` 时服务端回 `Resp` 帧 |
| `isBackground` | 否 | 后台状态 |
| `v` | 否 | 以 JSON 一次性传上述参数的替代形式 |

同一 `userID + platformID` 重复登录会踢掉旧连接（客户端收到 2002 后需重新取 token 再连）。

### 11.2 帧格式

请求（JSON SDK）：

```json
{
  "reqIdentifier": 1003,
  "token": "<token>",
  "sendID": "u_a",
  "operationID": "op-001",
  "msgIncr": "1",
  "data": { ... }
}
```

响应：

```json
{
  "reqIdentifier": 1003,
  "msgIncr": "1",
  "operationID": "op-001",
  "errCode": 0,
  "errMsg": "",
  "data": { ... }
}
```

`data` 为对应请求的响应体（JSON SDK 为 JSON，Go SDK 为 gob 编码的字节流）；`msgIncr` 由客户端递增，用于请求响应配对。

### 11.3 指令表

| 指令 | 名称 | 说明 |
| --- | --- | --- |
| 1001 | GetNewestSeq | 获取会话最大 Seq |
| 1002 | PullMsgBySeqList | 按 Seq 区间批量拉取 |
| 1003 | SendMsg | 发送消息（在线路径） |
| 1004 | SendSignalMsg | 发送信令消息（不落库） |
| 1005 | PullMsg | 拉取消息 |
| 1006 | GetConvMaxReadSeq | 会话已读/最大 Seq |
| 1007 | PullConvLastMessage | 拉取会话最后一条 |
| 2001 | PushMsg | 服务端推送新消息 |
| 2002 | KickOnlineMsg | 被踢下线 |
| 2003 | LogoutMsg | 登出 |
| 2004 | SetBackgroundStatus | 前后台切换 |
| 2005 | SubUserOnlineStatus | 订阅用户在线状态 |
| 3001 | DataError | 数据错误 |

### 11.4 心跳

- 服务端按 `websocketTimeout` 与心跳周期发送 Ping，客户端必须回 Pong；连续未响应会被断开。
- 客户端也可主动 Ping，收到 Pong 即视为链路存活。
- 断线后重连必须先用 1001/1002 补齐 `hasReadSeq` 之后的消息，再恢复推送。

## 12. 兼容性说明

- 字段命名统一为小驼峰（`userID`、`clientMsgID`），与 `aim-protocol` protobuf JSON 命名一致。
- 所有分页接口使用 `offset` / `count`（部分 RPC 层为 `pageNumber` / `showNumber`，API 层已做转换）。
- 时间戳统一为毫秒级 Unix 时间（`sendTime`、`createTime`），服务端时钟必须在 NTP 同步范围内，否则预签名 URL 与消息排序会异常。
- 已移除 MongoDB 相关字段与接口（如 `docID` 形式的存储细节不对外暴露），客户端不应依赖任何旧 Mongo 概念。
