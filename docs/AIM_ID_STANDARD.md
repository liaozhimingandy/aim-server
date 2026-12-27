# AIM ID Standard 1.1

本文件是 AIM 全部标识符的**唯一事实源**。代码、文档、客户端实现与本文件冲突时，以本文件为准并同步修改。

## 1. 主键

| 对象 | 规则 | 长度 | 生成点（服务端） |
| --- | --- | --- | --- |
| `user_id` | `u_` + UUIDv7（32 位小写十六进制，无短横线） | 34 | `pkg/auth/service/service.go` `defaultUserID()` |
| `group_id` | `g_` + UUIDv7 | 34 | `internal/rpc/group/group.go` `GenGroupID()` |
| `ban` 记录 | `ban_` + UUIDv7 | 36 | `pkg/common/storage/database/pg/account.go` |
| `aim_id`（对外公示） | `aim_` + 12 位 base32（字符集去 `i/l/o/0/1`） | 16 | `pkg/common/idgen` `NewAimID()` |
| `client_msg_id` | UUIDv7（32 位十六进制，无前缀） | 32 | `idgen.New()` / SDK `utils.GetMsgID` |
| `server_msg_id` | UUIDv7 | 32 | 消息落库时生成 |

UUIDv7 结构：48 位毫秒时间戳 + 12 位单调计数 + 62 位 `crypto/rand`。同毫秒计数用尽时把时间戳推进 1ms，保证严格单调、不重复。**时间有序只用于物理存储与排障**，业务排序一律以 `conversation_seq` 为准。

前缀（`u_` / `g_` / `ban_`）只用于人眼识别与日志排查，**不参与唯一性判断**，也不承担与账户中心 `account_id` 的隔离（隔离靠"不派生"：`user_id` 绝不来自手机号/邮箱/昵称/Logto subject）。

一个已知取舍：UUIDv7 前 48 位是毫秒时间戳，`user_id` 能反推注册时刻，这是时间有序主键的固有代价；`aim_id` 不含时间戳，对外暴露一律用它。

### 保留 ID（人工可读，非 UUIDv7）

| ID | 用途 | 说明 |
| --- | --- | --- |
| `u_aim_team` | AIM 官方系统通知账号 | 迁移 `0031_aim_team_notifications.sql` 种入；`user_name='aim_team'` 由唯一索引占住，普通注册无法冒用 |

保留 ID 与 34 字符的生成 ID 长度不同、不会碰撞；客户端解析必须能处理它的内部下划线（见 §2）。

## 2. 会话 ID

| 会话类型 | 规则 | 示例 |
| --- | --- | --- |
| 单聊 | `si_` + 较小 `user_id` + `$` + 较大 `user_id` | `si_u_0192ab…$u_0192cd…` |
| 单聊通知 | `sn_` + 较小 `user_id` + `$` + 较大 `user_id` | `sn_u_0192ab…$u_0192cd…` |
| 通知 | `n_` + 较小 `user_id` + `$` + 较大 `user_id`；群通知 `n_` + `group_id` | `n_u_0192ab…$u_0192cd…` |
| 读群 | `sg_` + `group_id` | `sg_g_0192ab…` |
| 写群 | `g_` + `group_id` | `g_g_0192ab…` |

唯一生成入口：服务端 `pkg/common/convid`（`pkg/msgprocessor`、`pkg/util/conversationutil`、存储层全部委托给它）；客户端对应实现见 §4。

### 为什么是 `$` 而不是 `_` 或 `.`

- **不能用 `_`**：`user_id` 自带 `u_` 前缀，`si_u_A_u_B` 无法无歧义切分。1.0 就栽在这里——`internal/api/ephemeral.go` 的生命周期广播把 `si_u_A_u_B` 切成 `"u"` 和 `"A_u_B"` 当收件人，单聊阅后即焚通知全部丢失；`internal/api/reaction.go` 按 `_` 切分后逐段比对 `uid`，永远匹配不上，单聊 Reaction 列表恒定 `1002 no access`。
- **不能用 `.`**：SDK Core 本地库按 `im_message_<conversationID>` 建表，GORM 会把表名里的 `.` 当 schema 分隔符，建表直接失败。
- `$` 既不出现在 `user_id`/`group_id` 里，也满足 SQLite/PostgreSQL 标识符、URL、Redis key 的要求。

### 解析规则（强制）

- 单聊会话 ID **只允许**按 `$` 切分（`convid.SplitSingle` / `SplitSingleConversationID` / `ConversationIds.peerOf` / `ConversationIDs.peer(of:me:)` / `conversationPeer`）。
- 解析失败一律返回空并走**会话记录**（`im_conversation.user_id`）取对端，**禁止**退化成按 `_` 盲切。
- 拿会话 ID 反推参与人后，必须用参与人重算一次会话 ID 做一致性校验（`msg/search_msg` 已这么做），否则构造 ID 可能读到别人的会话。

## 3. 数据与兼容

1.1 与 1.0 的会话 ID 不兼容：库里既有 `si_u_A_u_B` 行不会被新代码识别。**服务端已提供在线迁移**，不再需要清库。

在线迁移由迁移文件 `0032_conversation_id_v1_1.sql` 完成（服务端启动时的 `POSTGRES_MIGRATE_ON_START=true` 自动执行）：它不切分字符串，而是用 `im_conversation` 自己的 `owner_user_id` + `user_id` 重算目标 ID，因此对 `si_u_A_u_B`、`si_<user_name>_<user_name>`、`si_<name>_u_<uuid>` 这些混杂写法都成立。三条安全约束：解不出唯一参与人 → 抛异常整批回滚；目标 ID 已被占用 → 抛异常整批回滚；空库自动 no-op；重复执行也是 no-op（只处理不含 `$` 的行）。

迁移覆盖的表（存在且有 `conversation_id` 列才处理）：`im_conversation`、`im_message`、`im_message_reaction`、`im_message_revoke`、`msg_idempotency`、`seq_conversation`、`seq_user`、`im_conversation_lifecycle_policy`、`im_message_lifecycle`、`im_message_lifecycle_receipt`、`im_media_view_once`。

2026-12-27 已在测试库实跑：73 行单聊会话 + 880 条消息全部重写为新格式，`single_id_mismatch=0`、`group_id_mismatch=0`。应用前的全库逻辑备份在 `D:\temp\im\backup\aim-db\aim-before-id11-20261227-121627.sql`。

仍需重建的是**客户端本地库**（服务端迁移不影响本地 SQLite）：

- SDK Core 本地：`im_conversation` 行 + 每个会话一张 `im_message_<conversationID>` 表（旧表不再被引用，可随库重建一并删除）。
- Android / iOS / Web：本机会话与消息缓存全部重建（重装或清应用数据）。

`group_id` 加 `g_` 前缀同理：旧群 ID（32 位十六进制或更早的纯数字）仍可被读取，但新群统一 `g_` 前缀；混存不影响功能（所有链路都把 `group_id` 当不透明字符串）。

## 4. 各端实现位置

| 端 | 文件 | 职责 |
| --- | --- | --- |
| 服务端 | `pkg/common/convid/convid.go` | 唯一实现 + 单测 `convid_test.go` |
| 服务端 | `pkg/msgprocessor/conversation.go`、`pkg/util/conversationutil/conversationutil.go` | 历史函数名，全部委托 `convid` |
| SDK Core | `pkg/utils/convid.go`、`internal/conversation_msg/api.go#getConversationIDBySessionType` | 本地推导会话 ID；单测 `convid_test.go` 用固定向量锁格式 |
| Android | `core/model/.../Models.kt` `ConversationIds` | 同规则 |
| iOS | `ChatIOS/Core/ConversationIDs.swift` | 同规则 |
| Web | `src/utils/conversation.ts` | 同规则；单测 `tests/unit/conversationIds.test.ts` |

各端单测都固定了同一组向量（`u_0192f3a4b5c607d8e9f0011223344556` / `u_0192f3a4b5c607d8e9f0011223344600`），任何一端改分隔符或排序规则都会先在自己的单测里失败。

## 5. 变更记录

| 版本 | 变更 |
| --- | --- |
| 1.0 | `user_id = u_ + UUIDv7`；`group_id = UUIDv7`（无前缀）；单聊会话 `si_<a>_<b>` |
| 1.1 | 单聊/通知会话改用 `$` 分隔；`group_id` 加 `g_` 前缀；明确"禁止按 `_` 盲切"与解析失败回落会话记录 |

## 6. 运行产物（改规则必须重建）

会话 ID 是在**客户端本地**推导出来的，所以只改源码不重建运行产物等于没改：旧产物仍会算出 `si_u_A_u_B`，与服务端对不上。改 ID 规则时必须同步重建下列三件产物。

| 产物 | 构建方式 | 存放位置 |
| --- | --- | --- |
| Android AAR（含三套 `.so`） | `scripts/build-android-abi.ps1` → `gradle :aim-sdk:assembleRelease` | `chat/core/aim-sdk/libs/aim-sdk-release.aar` |
| Web wasm | `docker run … golang:1.27-alpine` 编 `wasm/cmd`（GOOS=js/GOARCH=wasm） | `aim-web/public/sdk/{aim.wasm,wasm_exec.js,aim-sdk.js,aim-db-bridge.js}` |
| iOS XCFramework | macOS 或 CI `build-ios-xcframework` | `chat-ios/Frameworks/AimSDK.xcframework` |

注意（Windows 本地构建）：`go build` 的 `CC` 不能带空格，NDK 路径必须走 8.3 短路径 `D:\PROGRA~1\Android\SDK\ndk\27.0.12077973\...`，否则 cgo 报 `C compiler "D:\\Program" not found`。

本仓库 `public/sdk/SHA256SUMS` 与 `build-info.json` 记录了当前生效的 wasm 版本，升级后必须一起更新（`vite.config.ts` 用 `version` 作二进制查询串，避免浏览器缓存旧内核）。