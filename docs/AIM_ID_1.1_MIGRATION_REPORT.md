# AIM ID Standard 1.1 改造交付报告

日期：2026-12-27　范围：Server / SDK Core / Android / iOS / Web / 文档 / 运行产物
规范正文见 `docs/AIM_ID_STANDARD.md`（唯一事实源），本文件只记录"改了什么、为什么、验到什么程度"。

## 0. 结论

| 项 | 状态 | 说明 |
| --- | --- | --- |
| 修复审计发现的两个 P1 bug | COMPLETE | ephemeral 生命周期单聊广播收件人为空、单聊 Reaction 恒定 1002 |
| 单聊会话 ID 改造 | COMPLETE（按 1.1 方案） | `si_<a>$<b>` 确定性复合键，**不是**随机 UUIDv7，理由见 §1 |
| 群 ID 加 `g_` 前缀 | COMPLETE | `g_` + UUIDv7；群会话自然变 `sg_g_*` / `g_g_*` |
| 五端代码同步 + 各自编译/单测 | COMPLETE | Server/SDK/Android/Web 均已跑通；iOS 仅改代码未编译（无 macOS） |
| 运行产物重建（AAR / wasm） | COMPLETE（本地构建） | 三 ABI `.so` + AAR + wasm 全部本地构建并替换 |
| 服务端部署（新镜像上线） | COMPLETE | `aim-server:local-addd40e-id11` 已上线，容器 healthy，`/healthz` 返回 `v27.1.0-beta` |
| 服务端数据迁移（1.0 → 1.1） | COMPLETE | 迁移 0030/0031/0032 全部执行；73 行单聊会话 + 880 条消息重写完成，校验 0 不一致 |
| 端到端双账号真机验证 | PARTIAL / 待登录 | 服务端与数据已就绪；模拟器已装新 APK，但停在登录页（需真实 Alsoapp 账号登录） |

## 1. 为什么单聊会话 ID 不是 `si_` + 随机 UUIDv7

会话 ID 不是服务端分配的，而是**双方都能本地推导**的键：

- SDK Core `internal/conversation_msg/api.go#getConversationIDBySessionType` 被 `notification.go`、`entering.go` 等内部路径和三端公开 API（`GetConversationIDBySessionType`）依赖；
- 客户端在**离线**状态下发出第一条消息、打开会话、建立本地 `im_message_<conversationID>` 表时，都需要先算出会话 ID。

若改成服务端随机 UUIDv7，就必须引入"会话登记表 + 服务端建会话 + 下发会话 ID + 三端导航重做"这一整套（Telegram/Signal 的不透明 room id 是建立在这个前提上的），属于跨端契约级改造，超出本轮范围。

因此采用业界在"本地可推导"场景下的通行做法：**确定性复合键**（WhatsApp/微信系 jid 同思路），并在此基础上做两件让它真正可运维的事：

1. 换分隔符解决歧义（`_` → `$`）；
2. 用前缀区分类型（`si_` / `sn_` / `n_` / `sg_` / `g_`），日志里一眼能看出是哪类会话。

## 2. 会话 ID 规则（1.1）

| 类型 | 规则 | 示例 |
| --- | --- | --- |
| 单聊 | `si_` + 较小 user_id + `$` + 较大 user_id | `si_u_0192ab…$u_0192cd…` |
| 单聊通知 | `sn_` + 较小 + `$` + 较大 | `sn_u_0192ab…$u_0192cd…` |
| 通知 | `n_` + 较小 + `$` + 较大；群通知 `n_<group_id>` | `n_g_0192ab…` |
| 读群 | `sg_` + group_id | `sg_g_0192ab…` |
| 写群 | `g_` + group_id | `g_g_0192ab…` |

分隔符选型：

- `_` 不可用：`user_id` 自带 `u_`，`si_u_A_u_B` 无法无歧义切分 —— 这正是下面两个 P1 bug 的根因；
- `.` 不可用：SDK Core 本地表名 `im_message_<conversationID>`，GORM 会把 `.` 当 schema 分隔符导致建表失败；
- `$` 在 SQLite/PostgreSQL 标识符、URL、Redis key 里都安全，且不出现在任何主键里。

## 3. 修复的两个 P1 bug

| # | 位置 | 症状 | 根因 | 修复 |
| --- | --- | --- | --- | --- |
| 1 | `internal/api/ephemeral.go#ephemeralSingleChatUsers` | 单聊阅后即焚的 `lifecycle` 广播收件人解析错，通知发给了 `"u"` 和 `"A_u_B"` 两个不存在的用户，等于全丢 | `strings.SplitN(rest, "_", 2)` 遇到 `si_u_A_u_B` 只能切出 `u` 和 `A_u_B` | 改用 `convid.SplitSingle`，按 `$` 切分并校验两端 |
| 2 | `internal/api/reaction.go#canAccessConversation` | 单聊 `ListReactions` 恒定返回 `1002 no access` | 按 `_` 逐段比对 uid，真实 `user_id`（`u_xxx`）永远匹配不上切出来的片段 | 改用 `convid.IsGroup` / `convid.SplitSingle` 比对参与人 |

两处都补了回归测试：`internal/api/convid_parse_test.go`
（`TestEphemeralSingleChatUsersResolvesBothSides`、`TestCanAccessConversationSingleChat`）。

顺带修掉的两处隐性风险：

- `internal/api/msg.go#fillSearchConversation` 不再按 `_` 猜参与人，改为 `convid.IsSingle` + `SplitSingle` + **用参与人重算会话 ID 做一致性校验**（防止构造 ID 读到别人的会话）；
- `pkg/common/idgen/idgen.go` 包注释里"char(32)"的说法与实际的 `text` 列不符，已改。

## 4. 改动清单

**Server**（`feat/ephemeral-messages`，未提交）
- 新增 `pkg/common/convid/{convid.go,convid_test.go}`：唯一实现（`Single`/`SingleNotification`/`Notification`/`NotificationGroup`/`Group`/`GroupShort`/`SplitSingle`/`IsSingle`/`IsGroup`/`GroupIDOf`/`SortedPair`，`Sep="$"`）
- 委托改造：`pkg/msgprocessor/conversation.go`、`pkg/util/conversationutil/conversationutil.go`、`pg/msg_store.go#singleConversationID`、`internal/api/{msg,reaction,ephemeral,account_notify}.go`
- 群 ID：`internal/rpc/group/group.go#GenGroupID` → `idgen.NewWithPrefix("g_")`

**SDK Core**（`feat/ephemeral-lifecycle`，未提交）
- 新增 `pkg/utils/convid.go` + `convid_test.go`（固定向量锁格式）；`GetConversationIDByMsg`/`GetConversationIDByGroupID`/`getConversationIDBySessionType` 全部改为调用它

**Android**（`fix/audit-video-http-client`，未提交）
- `core/model/.../Models.kt#ConversationIds`（`SEP="$"`、`isGroup` 含 `g_`、`peerOf` 只认 `$`）、`NotificationCoordinator.kt` 自聊过滤；相关单测同步

**iOS**（`feat/v27-quality`，未提交，未编译）
- `ChatIOS/Core/ConversationIDs.swift` + `Tests/AimIOSTests/ConversationIDsTests.swift`

**Web**（`fix/audit-web-seq-and-session`，未提交）
- `src/utils/conversation.ts` + 新增 `tests/unit/conversationIds.test.ts`

**文档**
- 新增 `docs/AIM_ID_STANDARD.md`（含 §6 运行产物重建）
- 更新 `docs/API_REFERENCE.md`、`docs/protocol/SDK_SERVER_COMPATIBILITY.md`、`docs/INTEGRATION_GUIDE.md`
- 更新 `AIM_v27.1.0-beta_team_account_reports/` 11 份报告中的会话 ID 写法

## 5. 运行产物（本轮已重建）

| 产物 | 大小 | SHA256 | 位置 |
| --- | --- | --- | --- |
| `aim-sdk-release.aar` | 26,284,243 B | `E1AEFE1942509C2B819B45F5E722C705C37057F55A163B5BCDEA5D5BC7F54E92` | `chat/core/aim-sdk/libs/` |
| `aim.wasm` | 38,826,593 B | `1f16b72d336026df7f41ca2b646e4c485a8799f7f98e39951e665832f3b29b4c` | `aim-web/public/sdk/`（已同步 `dist/sdk`） |
| `app-debug.apk` | 159,614,825 B | — | `chat/app/build/outputs/apk/debug/` |

旧 AAR 备份：`D:\temp\im\backup\v27.1.0-beta\aim-sdk-release.aar.before-id11`。
AAR 内含三套 `.so`：arm64-v8a 23.5 MB / armeabi-v7a 22.7 MB / x86_64 25.0 MB。
`public/sdk/{SHA256SUMS,build-info.json}` 已同步（`version=v27.1.0-beta-id1.1`，作为 wasm 缓存查询串）。

Windows 本地构建两个坑（已在规范文档记录）：

- `go build` 的 `CC` 不能带空格，NDK 必须走 8.3 短路径 `D:\PROGRA~1\Android\SDK\ndk\27.0.12077973\...`，否则 cgo 报 `C compiler "D:\\Program" not found`；
- `scripts/build-android-abi.ps1` 里 `$ndk` 取自 `ANDROID_HOME`（含空格），直接跑必然踩上面那条，需手工用短路径调三个 clang wrapper。

## 6. 验证矩阵

| 环节 | 命令 | 结果 |
| --- | --- | --- |
| Server 编译 | `go build ./...` | PASS |
| Server 全量测试 | `go test ./pkg/... ./internal/...` | PASS（全 `ok`） |
| Server 空库迁移 | `TestMigrateEmptyDatabase`（隔离库） | PASS，tables=48 migrations=32 |
| 回归用例 | `convid_parse_test.go` 两个用例 | PASS |
| SDK 编译 | `CGO_ENABLED=0 go build ./...` | PASS |
| SDK 单测 | `go test ./pkg/utils/ ./internal/conversation_msg/ ./internal/interaction/` | PASS；`TestConversationIDFormat`/`TestSplitSingleConversationID` PASS |
| Android 单测 | `:core:model:testDebugUnitTest :core:aim-sdk:testDebugUnitTest`（新 AAR） | PASS |
| Android 编译 | `:app:compileDebugKotlin` / `:app:assembleDebug`（新 AAR） | PASS |
| Web 类型 | `npx tsc --noEmit` | PASS |
| Web 单测 | `npx vitest run tests/unit/conversationIds.test.ts` | 5/5 PASS |
| Web 构建 | `npm run build` | PASS（wasm 已进 `dist/sdk`） |
| iOS 编译 | — | 未执行（本机无 macOS） |
| 服务端部署 | `docker compose up -d --pull never`（`aim-server:local-addd40e-id11`） | 容器 `prod-aim-server-api-01` healthy |
| 服务端对外入口 | `curl -k https://api.aim.alsoapp.com/healthz` | `{"service":"aim-api","status":"ok","version":"v27.1.0-beta"}` |
| 线上迁移 | `schema_migrations` | 32 条，含 `0030` / `0031` / `0032` |
| 线上数据 | SQL 校验 | `old_single_rows=0`、`new_single_rows=73`、`msgs_on_new=880`、`single_id_mismatch=0`、`group_id_mismatch=0` |
| 迁移可重复执行 | 隔离库二次执行 0032 | `0 single-chat conversation id(s) rewritten`（no-op） |
| 端到端（双账号互发、单聊阅后即焚、单聊 Reaction、群会话） | — | PARTIAL：新 APK 已装进模拟器并正常启动，停在登录页，待真实账号登录后验 |

## 7. 上线记录（2026-12-27 12:17）

1. 备份：`pg_dump` 全库 → `D:\temp\im\backup\aim-db\aim-before-id11-20261227-121627.sql`（4.0 MB）；`deploy/standalone/.env` 也已备份。
2. 构建镜像：`docker build -t aim-server:local-addd40e-id11 .`（`GIT_COMMIT=addd40e`，`VERSION=v27.1.0-beta-id1.1`）；运行时镜像只含二进制 + 配置 + entrypoint（构建期守卫通过）。
3. 切换：`.env` 的 `AIM_SERVER_IMAGE` 改为 `aim-server:local-addd40e-id11`，`docker compose up -d --pull never` 重建 `prod-aim-server-api-01`。
4. 启动即迁移：`0030`（阅后即焚 4 张表）、`0031`（`u_aim_team` + `im_account_event`）、`0032`（会话 ID 重写）全部执行；`0029 → 0032` 累计 32 条迁移。
5. 结果核对：73 行单聊会话与 880 条消息的 `conversation_id` 全部变为 `si_<a>$<b>`；139 行群会话 `sg_<group_id>` 不变（`group_id_mismatch=0`）；`im_user` 已种入 `u_aim_team`；healthz 返回 `v27.1.0-beta`。

回滚方式：`AIM_SERVER_IMAGE=registry.cn-hangzhou.aliyuncs.com/liaozhiming/aim-server:sha-01d724` + `docker compose up -d`（旧镜像仍在本地），再按备份恢复数据（注意 0032 已经把会话 ID 改写，回滚旧镜像需同时恢复备份）。

## 8. 升级步骤（现在已是自动流程）

1. 部署新 Server 镜像（迁移 0032 自动执行，把旧单聊会话 ID 就地重写成 `si_<a>$<b>`，无需清库）；
2. 客户端重装或用新版安装包覆盖（本地 SQLite 的旧 `im_message_si_A_B` 表不再被引用，建议清应用数据），重新登录；
3. 两个账号验证：单聊会话 ID 为 `si_<a>$<b>`、群 ID 为 `g_*`、单聊阅后即焚通知能到、单聊 Reaction 列表正常。

## 9. 未完成

- 端到端双账号验证：模拟器已装 `app-debug.apk` 并启动到登录页，需要真实 Alsoapp 账号登录后继续（可由用户登录，或提供测试账号）；
- iOS 编译与 XCFramework 重建（需 macOS 或 SDK 专用分支 CI）；
- 38 个历史群仍是纯数字 `group_id`（新群才是 `g_` 前缀），如要统一可再加一支迁移按 0032 的模式批量加前缀；
- 五端改动均未 commit、未 push。