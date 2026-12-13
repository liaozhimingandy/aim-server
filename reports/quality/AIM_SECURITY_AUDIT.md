# AIM 安全审计报告

## 1. 身份与准入

- HTTP：仅 `/auth/get_admin_token`、`/auth/parse_token` 在鉴权白名单；其余接口要求 `token` 头。
- WS：`message_handler` 对 `Req.token` 做解析，未通过直接返回错误码；管理端 token 使用 `platformID=10`。
- Token 存储：用户 token 落 Redis `UID_PID_TOKEN_STATUS:<userID>:<PlatformName>` hash，值 `0` 正常、`2` 被踢，TTL 90 天；管理员 token 不落 Redis。
- 多端策略：`share.yml#multiLogin.policy=1`，被踢端通过状态位感知。

## 2. 本轮修复的安全相关问题

| 编号 | 问题 | 影响 | 修复 |
|---|---|---|---|
| S-01 | `SearchMessage` 群信息 nil 解引用 | 任意登录用户可触发 rpc-msg panic（可用性攻击） | nil 保护 |
| S-02 | 通知拉取区间无上限 | 构造超大 `Begin..End` 造成内存/查询放大 | `Num` 截断 + 1000 硬上限 |
| S-03 | 网关状态读锁下写 | 并发状态错乱，race 可被放大为状态欺骗 | atomic 化 |

## 3. 输入与越权检查

- SQL：PG 数据层全部参数化，未发现字符串拼接 SQL；`SearchMessage` 时间条件已参数化。
- 消息权限：`PullMessageBySeqs` 通过 `ConversationLocalCache.GetConversation(ctx, userID, conversationID)` 校验会话归属，非成员无法拉取。
- 媒体：`rpc-third` 生成带签名的 MinIO URL；端到端验证接收方可 200 打开，未登录不可直接枚举（依赖 bucket 策略）。
- 文件上传：有大小与类型配置项，需在部署配置中确认生产值。
- WS 输入：帧大小、字段长度依赖框架限制；未做专项 fuzz。

## 4. 敏感信息

| 项 | 现状 | 风险 | 建议 |
|---|---|---|---|
| `config/share.yml#secret` | 示例值 `openIM123` | 若用于生产即弱密钥 | 部署时强制外部注入 |
| MinIO access/secret | 配置样例明文 | 仓库泄露风险 | 用 Secret 管理，禁止入库 |
| PG 连接串 | 配置样例明文 | 同上 | 同上 |
| 日志 | `log.ZError` 不打印 token；`ApiRequest` 会打印 body（含 secret） | 调试日志泄露管理员密钥 | 生产关闭 Debug，或对 `secret` 字段脱敏 |

## 5. 依赖安全

- Server 依赖已本地化为 `aim-im/aim-protocol`、`aim-tools`；无 Mongo 驱动。
- 未执行 CVE 扫描（本机离线，`GOPROXY=off`，无法拉取 `govulncheck` 数据库）。因此**不能声称无已知漏洞**。
- SDK 仍依赖 `openimsdk/protocol`、`openimsdk/tools`，版本较旧，属于依赖独立化与升级的待办项。

## 6. 未修复风险

1. 配置密钥明文（P1 运维项）。
2. 缺少登录/发消息速率限制（P2），网关层未见限流中间件。
3. Debug 日志打印请求体（P2）。
4. 没有针对 IDOR 的系统化测试；当前靠会话归属校验，建议补“非成员拉取/搜索/已读”的负向用例。
5. 未做 `govulncheck`/依赖 CVE 扫描（环境限制）。

## 7. 结论

本轮修复了两个可远程触发的可用性缺陷，未发现新的越权读写路径。密钥管理与限流仍需在部署前落实。
