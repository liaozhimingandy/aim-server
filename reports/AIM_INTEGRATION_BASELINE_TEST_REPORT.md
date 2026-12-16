# AIM SDK + Server 联合基线测试报告（AIM_INTEGRATION_BASELINE_TEST_REPORT）

- 执行时间：2026-12-11（UTC+8）
- 代码版本锚点：
  - aim-core-sdk：`5f8f206ff16de81d064d3cc96a47cebd6e427ebc`（v0.1.0）
  - aim-server：`8258b8b1918ca9c3c112eee1ad4bba1724010273`（v0.1.0）
- Server 运行方式：用新仓库代码重建的 12 个 exe 启动 11 进程（7 RPC + push + msgtransfer + api + gateway，另加 api/gateway 第二实例），配置在 `aim-work\config`，静态服务发现。
- SDK 运行方式：`aim-work\sdkdrive\` 驱动源码 `replace github.com/openimsdk/aim-sdk-core/v3 => D:/temp/im/workspace/aim-core-sdk`，`GOARCH=386 CGO_ENABLED=1` 编译 `sdkdrive.exe`，仅调用 SDK 公共 API。
- 基础设施：`yourim-p06-mongo`(mongo:7.0, 37117)、`yourim-p06-redis`(redis:7-alpine, 16479)、`yourim-p06-kafka`(apache/kafka:3.9.0, 19194)、`yourim-p06-minio`(aim/minio:local, 10005/10006)，库 `yourim_p06`。
- 日志证据：`sdk-a.log`、`sdk-b.log`、`srv-test.log`、`logs\*.out.log`、Mongo 查询脚本 `mongo-evidence*.js`、`mongo-pause2.js`。

## 1. 账号与连接

| 场景 | 结果 | 证据 |
|---|---|---|
| 用户 A 注册/登录 | PASS | `aim_sdk_a`：`[conn] success`（SDK login + WS 连接成功） |
| 用户 B 注册/登录 | PASS | `aim_sdk_b` 同上 |
| Token 验证 | PASS | HTTP 获取 user token 后 SDK 登录成功 |
| WebSocket 建立/心跳 | PASS | 长连接建立、在线收发正常 |
| 断线重连 + 1001 拉取 | PASS | `harness -stage reconnect`：close→reconnect→1001 成功，conversations 10→10 |
| 登录状态恢复 | PASS | 重连后会话列表与消息同步正常 |

## 2. 单聊（文本）

| 项 | 结果/数据 |
|---|---|
| 好友申请 → 接受 | PASS：A `AddFriend`，B 收到申请并 `AcceptFriendApplication`，A 收到 `friend-app-accepted`/`friend-added` 回调 |
| 建立单聊 | PASS：`GetOneConversation` 返回 `si_aim_sdk_a_aim_sdk_b` |
| A 发文本（真实 SDK） | PASS：clientMsgID `414f581331b7fb7a5ed23d585f9398b8`，serverMsgID `7f9f43aecea723a749a9b473f0f7d641`，seq=3，content_type=101 |
| B 在线接收 | PASS：`[recv]` 收到 type=101 seq=3 |
| MongoDB 持久化 | PASS：`msg` 集合 `doc_id=si_aim_sdk_a_aim_sdk_b:0` 内存在该消息，server_msg_id 与 SDK 返回一致，出现次数 1 |
| 历史拉取/Seq 连续 | PASS：离线/重连拉取无缺（`-stage offline` pre 159 → post 160） |
| 发送失败反馈 | PASS：MongoDB 暂停时 RPC 返回超时，客户端收到失败（无假成功） |

## 3. 媒体（图片与文件）

| 场景 | 结果/数据 |
|---|---|
| 图片发送（SDK） | PASS：cid `d1300cca192996269ad457f445f6225f`，sid `1fe002b89acb7293b1b0ecd51aa5a767`，seq=4，type=102；B 端收到 seq=4 type=102 |
| 文件发送（SDK） | PASS：cid `b123e4aecf268204030aa241093bfd9a`，sid `87a4900ad525e420e2ff1c8c24d99ee2`，seq=5，type=105；B 端收到 seq=5 type=105 |
| 图片上传/下载 | PASS：`-stage media` 图片 URL HTTP 200，1474 bytes；`objtest full` initiate 命中 hash，download 200，1474 bytes，sha256 一致 |
| 文件上传/下载 | PASS：文件消息落库并拉取，`name=testfile.zip`，1 MB 对象可下载（对象存储记录存在） |
| 权限/访问地址 | PASS：接收方通过服务端返回 URL 直接访问对象（MinIO 端口 10005 正常） |
| 错误处理 | PASS（协议级）：不存在的对象/上传失败返回错误，未伪造成功（沿用上一阶段验证结论） |

## 4. ClientMsgID 幂等与重复提交

| 场景 | 结果/数据 |
|---|---|
| 协议级重复提交（同 clientMsgID 两次） | PASS：两次 serverMsgID 均为 `d0e87e8b555286ee296723012b368e59`，存储 1 条（seq=157） |
| 协议级 3 轮重复 | PASS：3 次返回同一 sid `adccf8acc687157fd606aa75fcfeed64`，seq=158 |
| 5 路并发重复 | PASS：唯一 serverMsgID 数 = 1（`815edfb4f38fd1c92a58bf78fbb50fcf`），seq=159，无重复 Seq |
| Mongo 业务消息计数 | PASS：`aim-v1-idem-1796962646575702000`、`aim-v1-idem-conc-1796962646639192000` 各 occurrences=1；SDK 文本/图片/文件三条 cid 各 occurrences=1 |
| 幂等状态记录 | PASS：`msg_idempotency` 35 条，全部 `status=PERSISTED` |
| SDK 侧重复提交行为 | 观察：SDK 本地直接拒绝（`10204 Only failed messages can be resent`），不会重复发到服务端 → 服务端幂等只在协议级验证，SDK 未覆盖“重复提交同一 cid”路径 |

> 结论：服务端幂等在协议层**已消除重复业务消息、重复 Seq**；SDK 客户端自带本地防重，真实客户端无法触发服务端重复提交场景，因此该项 PASS 的证据来自协议级调用链 + Mongo 计数，而非 SDK。

## 5. 离线、群聊、多端

| 场景 | 结果 |
|---|---|
| 离线消息补拉 | PASS：`-stage offline` preSeq=159→postSeq=160，重连 1002 拉取成功 |
| 群聊（新建） | PASS：`-stage groupnew -group g_aim_base_1` 建群、添加成员、在线扇出 seq=2，离线成员拉取 maxSeq=2 |
| 旧群回归 | FAIL（环境数据）：`-stage group`（g_p06）群已解散、`-stage multi` 用户已存在，非代码缺陷 |
| 多端登录/同步 | NOT_TESTED（本轮 SDK 驱动单实例，未做同账号双端） |

## 6. 可靠性

| 场景 | 结果/数据 |
|---|---|
| 网络中断恢复 | PASS：`-stage reconnect` 重连成功、会话数一致；SDK 断线后恢复登录态 |
| 服务端短暂不可用（Mongo 暂停 15s） | PASS（最终一致）：发送请求超时 FAIL，恢复后该消息仅持久化 1 次（sid `c8adc9119c6e84bd96f0606aa1b53b3b`，seq=163，occurrences=1）；恢复后新消息 seq=164 正常 |
| Kafka 消费确认/多分区 | 沿用 P0.7-C 双分区注入报告结论（本轮未重复注入）；本轮单分区 toMongo 消费正常，无丢消息 |
| Kafka 消费组 Offset | NOT_TESTED：broker 仅暴露 19194 单监听器，容器内 CLI 无法 bootstrap；以 Mongo 落库与消息延迟间接佐证 |
| Seq 高水位恢复（删除 Redis 缓存） | PARTIAL：删除 `MALLOC_SEQ:si_aim_sdk_a_aim_sdk_b` 哈希后，下一条消息 seq=52（未回到 0/1），Redis 重建为 CURR=52/LAST=102；Mongo `seq` 文档 `max_seq=102`。说明分配从持久化高水位块恢复，但消息集合中该会话实际最大持久 seq 仅 52 → 存在“已分配未持久化”空洞，无法证明 6..51 从未被使用 |
| Seq 不复用（同会话重复 seq） | 未观察到重复 seq；但上述高水位与持久化不一致使“绝不复用”不能强断言，列为风险 |
| 数据库写入失败重试 | PARTIAL：Mongo 暂停期间仅超时，无重复写入；未构造“写成功但应答失败”的精确故障，写入失败后的幂等重试路径未独立验证 |
| 群成员变化后的会话同步 | NOT_TESTED |

## 7. 对最终问题的回答

| 问题 | 回答 |
|---|---|
| 文本消息是否正常？ | 是。真实 SDK 发送、B 端接收、Mongo 持久化、seq 一致。 |
| 图片是否正常？ | 是。上传、消息、接收、URL 下载 200、字节数与 sha256 一致。 |
| 文件是否正常？ | 是。文件消息与对象下载均通过。 |
| 重复消息是否彻底解决？ | 服务端协议层是：重复/并发同一 ClientMsgID 只产生一条消息、一个 Seq、返回同一 serverMsgID；SDK 端另有本地拦截。但“数据库写入失败后重试”未做精确注入，不能宣称 100% 彻底。 |
| Seq 是否保证不复用？ | 不能强断言。缓存丢失后能从高水位块恢复、未见重复 seq，但 seq 文档（102）与消息集合最大持久 seq（52）不一致，存在空洞使用不明；需后续补强。 |
| 真实客户端是否完成完整闭环？ | 是（除重复提交由 SDK 本地拦截、群聊/多端未覆盖）：注册→登录→搜索/加好友→单聊→文本/图片/文件→接收查看，均用 SDK 公共 API 跑通。 |
| 还有哪些问题会阻止进入系统级测试？ | ① Seq 高水位与持久化不一致未闭环；② 幂等的“写库失败重试”路径未验证；③ 多分区消费确认仅沿用旧结论；④ 多端/群成员变更未测；⑤ 平台（Android/iOS/WASM）无工具链。 |

## 8. 汇总状态

- 联合测试结论：**PASS（核心业务闭环）/ PARTIAL（可靠性边界）**
- 所有 PASS 均有请求/响应、ServerMsgID、ClientMsgID、Seq、Mongo 记录或日志证据；未以编译成功替代业务验证。
