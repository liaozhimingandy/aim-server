# AIM V1 系统级测试计划（AIM_V1_SYSTEM_TEST_PLAN）

- 制定时间：2026-12-11
- 代码基线：SDK `aim-core-sdk` `27ccdeb28943a32424f3441e5ae60fa81774c460`（v0.1.0）；Server `aim-server` `ae7fae408390e949950f5f60c77ada7ebfc51b26`（v0.1.0）
- 测试对象：上述两仓库重新构建的 Server 二进制 + 真实 SDK 调用链
- 前置门禁：**Seq 门禁未通过（SEQ_UNSAFE）**，因此本计划可提交审批，但“第六组故障注入”必须等门禁修复或风险书面接受后才执行

## 1. 测试目标

1. 证明 AIM 在真实客户端调用链下可完成账号、好友、单聊、离线、群聊、媒体、多端的业务闭环。
2. 证明同一 ClientMsgID 的重复/并发提交只产生一条业务消息、一个 Seq、一个 ServerMsgID。
3. 证明 Seq 在常见故障（缓存丢失、进程重启、多实例、Kafka 重投）下不复用；暴露并确认值回退类风险。
4. 证明 Kafka 至少一次语义下的消费确认、重投、分区隔离行为可观测、可解释。
5. 建立可复现的证据链（请求/响应、日志、Mongo、Redis、Kafka、对象存储）。

## 2. 测试范围

- 覆盖：C1 账号与关系、C2 单聊、C3 离线、C4 群聊、C5 多端、C6 媒体、C7 消息可靠性、C8 部署与恢复、C9 平台。
- 不覆盖：生产部署、PostgreSQL 迁移、DLQ 与全量恢复扫描、C6 全量消息状态一致性改造。
- 不修改：业务代码、协议、Schema、Seq 算法、幂等状态机、生产配置。

## 3. 测试环境

| 项 | 值 |
|---|---|
| 工作区 | `D:\temp\im\workspace\aim-work`（隔离） |
| 服务进程 | 7 RPC + push + msgtransfer + api×2 + gateway×2（`start-aim.ps1`） |
| Mongo | `localhost:37117`，库 `yourim_p06` |
| Redis | `localhost:16479`，standalone |
| Kafka | `localhost:19194`，topic：toRedis/toMongo/toPush/toOfflinePush |
| MinIO | `localhost:10005`，bucket `openim`，`publicRead:false` |
| API | `http://127.0.0.1:10002`（备用 10102） |
| WS | `ws://127.0.0.1:10001`（备用 10101） |
| 当前状态 | 服务进程与端口实测在线；**Docker CLI 无响应，容器状态未核实**（EN-01） |

## 4. 测试账号

| 账号 | 用途 |
|---|---|
| `aim_sdk_a` / `aim_sdk_b` | SDK 真实链路主账号 |
| `aim_sys_a1..a3`、`aim_sys_b1..b3` | 系统测试新建账号（避免历史数据污染，建议每轮重建） |
| `u_a`/`u_b` | 协议 Harness 对照 |
| `imAdmin` | 管理端/群操作辅助 |

账号命名规则：`aim_sys_<轮次>_<角色>`，便于按前缀清理（仅清理本轮自建数据）。

## 5. 执行顺序（按业务闭环优先）

| 组 | 内容 | 依赖 | 预计 |
|---|---|---|---|
| G1 | 账号、好友、单聊文本 | 服务在线 | 0.5 天 |
| G2 | 离线消息与多端 | G1 | 1 天 |
| G3 | 群聊 | G1 | 1 天 |
| G4 | 图片与文件 | G1，MinIO 可用 | 0.5 天 |
| G5 | 幂等与 Seq 安全 | G1，Docker 可用（只读核对） | 1 天 |
| G6 | 故障注入与服务恢复 | G1–G5、Seq 门禁通过或风险签字 | 2–3 天 |
| G7 | 多平台验证 | 对应工具链 | 2 天（可并行，最后执行） |

## 6. 测试场景

### G1 账号、好友、单聊

| ID | 场景 | 步骤 | 预期/证据 | PASS 标准 |
|---|---|---|---|---|
| C1-01 注册 | 新账号 A/B 注册 | 调 register API；SDK 登录 | errCode=0，返回 userID/token | 两端可登录 |
| C1-02 登录与 Token | SDK 登录并建 WS | 日志 `login success`、`ws connected` | 连接成功、心跳正常 | 30 分钟不掉线 |
| C1-03 Token 校验 | 错误/过期 token 调 API | 调 user profile | errCode 非 0（401 类） | 拒绝且不泄露数据 |
| C1-04 用户资料/搜索 | A 搜 B | `SearchUsers`/API | 返回 B 资料 | 能按 ID/昵称命中 |
| C1-05 添加好友 + 双向回调 | A 申请，B 接受 | 监听 `OnFriendApplicationAdded`/`OnFriendAdded` | 双方各收到对应回调 | 双方好友列表均含对方 |
| C1-06 删除好友 + 恢复 | 删除后重建登录 | 调 delete friend；重登 | 关系消失，重登后状态一致 | 无残留关系 |
| C2-01 单聊文本在线 | A 发 B 收 | SDK send text | ServerMsgID/ClientMsgID/接收 seq | B 收到且内容一致 |
| C2-02 持久化 | 发送后查 Mongo | `msg` 集合 doc | `client_msg_id` 1 条，seq 正确 | 落库唯一 |
| C2-03 历史/增量 | B 拉历史 + 1002 增量 | SDK getAdvancedHistoryMessageList | 消息连续、无重复 | 与发送记录一致 |
| C2-04 Seq 空洞 | 制造空洞后拉取 | 观察 sync | 空洞不阻塞后续消息 | 客户端可正常前进 |
| C2-05 发送失败反馈 | 断网发送 | SDK send | 返回失败，不落库 | 状态为 failed，可重发 |

### G2 离线与多端

| ID | 场景 | 步骤 | 预期/证据 | PASS 标准 |
|---|---|---|---|---|
| C3-01 离线消息补拉 | B 下线，A 发 3 条，B 登录 | 1002 增量 | B 收到 3 条，seq 连续 | 无缺失/重复 |
| C3-02 离线 Push 通知 | B 离线，A 发消息 | 查 push 日志/APNs-FCM 模拟端 | 产生离线推送任务 | **与补拉分开判定**，不得以补拉成功代替 |
| C3-03 长时间离线 | B 离线 1 小时后登录 | 增量拉取 | 补齐且顺序正确 | 无重复 |
| C5-01 多端登录 | 同账号 2 设备 | SDK 双实例（或两账号容器） | 两端均在线 | 消息两端可见 |
| C5-02 多端同步 | A 发消息 | 观察两端 | 两端同 seq | 无错序 |
| C5-03 多端已读 | 一端已读 | 调 markRead | 另一端已读状态同步 | 一致 |
| C5-04 断线重连 | 断网 30s 恢复 | 重连 + 1001/1002 | 会话数与 seq 恢复 | 无重复消息 |

### G3 群聊

| ID | 场景 | 预期/证据 |
|---|---|---|
| C4-01 建群 | 创建成功，群 ID/成员列表正确 |
| C4-02 邀请/加入 | 被邀请者收到通知并进群 |
| C4-03 退出/移除 | 成员列表更新，会话同步 |
| C4-04 群消息在线扇出 | 在线成员各收到 1 条，seq 相同 |
| C4-05 群消息离线同步 | 离线成员登录后补齐，seq 连续 |
| C4-06 成员变化后的会话同步 | 新成员可见历史（按策略），退群者不再收到 |
| C4-07 多端群状态一致 | 两端成员列表/消息一致 |

### G4 媒体

| ID | 场景 | 预期/证据 |
|---|---|---|
| C6-01 图片上传 | initiate 命中/上传成功，返回 URL |
| C6-02 图片下载 | HTTP 200，字节数一致，sha256 匹配 |
| C6-03 文件上传/下载 | 大小、哈希一致；消息 type=105 |
| C6-04 完整性校验 | 下载文件 sha256 与源文件一致 |
| C6-05 权限 | 未授权/不存在对象返回 403/404；`publicRead:false` 下匿名访问受控 |
| C6-06 URL 过期/访问控制 | 过期 URL 拒绝或需重新签名 |

### G5 幂等与 Seq 安全

| ID | 场景 | 步骤 | 证据 | PASS 标准 |
|---|---|---|---|---|
| C7-01 重复 ClientMsgID（2 次） | 协议 Harness 同 cid 发两次 | 响应 + Mongo | 同 serverMsgID，1 条消息，1 个 seq |
| C7-02 3 轮重复 | 连续 3 次 | 同上 | 同上 |
| C7-03 5 路并发 | 并发同 cid | Mongo count | 1 条消息、1 个 seq |
| C7-04 幂等状态 | 查 `msg_idempotency` | 记录 | 最终 PERSISTED，无重复记录 |
| C7-05 写库成功响应丢失 | 在 toMongo 后断连客户端 | 重试 | 返回原 serverMsgID，不新增消息 |
| C7-06 RESERVED 假成功 | 阻断 Kafka 生产后重试 | 响应 + 消息 | **预期当前实现 FAIL**（静默丢失）；记录现状，修复后复测 |
| C7-07 Seq 键丢失重建 | 仅删除目标会话 Key（AIM 隔离环境） | 新消息 seq | 从 Mongo `max_seq` 之上分配，不复用 |
| C7-08 Seq 值回退（只读推演） | 不实际注入；代码+数值推演 | 报告 | 确认风险存在；修复后做恢复测试 |
| C7-09 多实例并发 | 双 msgtransfer 同会话并发 | Mongo/Redis | 无重复 seq |
| C7-10 Kafka 重放 | 重投已持久化 offset | Mongo | 无新消息、seq 不变 |

### G6 故障注入与服务恢复

| ID | 注入 | 方法（AIM 隔离环境） | 预期 | 证据 |
|---|---|---|---|---|
| C7-11 Mongo 暂停 | `docker pause yourim-p06-mongo` 15s | 发送超时、恢复后仅 1 条 | 超时/客户端失败，恢复后无重复 |
| C7-12 Mongo 恢复 | `unpause` | 消费恢复、无丢消息 | offset 推进 |
| C7-13 Kafka 消费失败 | 停 toMongo 消费者 / 错误注入 | 不 Mark offset，重投 | 无丢/无重 |
| C7-14 Kafka 重放 | 重置消费组 offset（仅测试组） | 幂等复用 seq | 不新增消息 |
| C7-15 MsgTransfer 重启 | kill + 重启 | 积压消费、seq 连续 | 无重复 |
| C7-16 Push 重启 | kill + 重启 | 上线后补推/不重复 | 记录限制 |
| C7-17 Gateway 断线 | 断网/重启 gateway | SDK 重连成功 | 会话恢复 |
| C7-18 多分区并发 | 临时扩 toMongo 分区（仅测试） | 各分区确认隔离 | offset 不互相阻塞 |
| C7-19 Offset 与落库核对 | kafka-consumer-groups + Mongo | 消费位置与消息一致 | 差值可解释 |
| C8-01 全服务启动/依赖 | 停止后按顺序启动 | 健康检查通过 | 全端口监听 |
| C8-02 RPC 互通 | 注册/登录/好友/会话/群/消息 | 各链路成功 | 无 5xx |
| C8-03 优雅关闭 | 发 SIGTERM | 无 panic、连接释放 | 日志正常退出 |
| C8-04 重启后恢复 | 全量重启 | 状态与 seq 恢复 | 无数据异常 |

### G7 多平台

| 平台 | 方式 | 判定 |
|---|---|---|
| Windows | 本机真实构建 + 运行 SDK 驱动 | PASS/FAIL |
| Linux | 交叉编译或容器内构建 | 仅编译则标“编译通过”，不得标运行通过 |
| macOS | 交叉编译；无设备则 NOT_TESTED | 区分 |
| Android | 需 NDK/模拟器或真机 | 缺工具链 → BLOCKED |
| iOS | 需 Xcode/真机 | 缺 → BLOCKED |
| WASM | `GOOS=js GOARCH=wasm` 构建 + 浏览器运行 | 未执行 → NOT_TESTED |

## 7. 证据采集

每个场景必须留存：

1. 客户端请求/响应原文（含 ClientMsgID、ServerMsgID、errCode）。
2. 服务端日志（api/msg rpc/msgtransfer/push，按 operationID 关联）。
3. Mongo 查询结果：`msg`（doc_id、seq、client_msg_id、server_msg_id）、`msg_idempotency`、`seq`。
4. Redis：`MALLOC_SEQ:<conv>` 的 CURR/LAST/TIME。
5. Kafka：topic/partition/offset、消费组 lag（Docker 可用时）。
6. 媒体：对象名、大小、sha256、HTTP 状态。
7. 服务重启/恢复时间线。

判定词：PASS / FAIL / BLOCKED / NOT_TESTED / OBSERVED，禁止用“界面显示成功”代替落库证据。

## 8. 判定标准

- **PASS**：预期结果全部满足，且有上述证据；重复消息/Seq 类必须同时有响应 + Mongo 计数 + Redis 状态。
- **FAIL**：出现重复消息、重复 Seq、静默丢失、服务不可用、数据不一致。
- **BLOCKED**：环境不可用（Docker/工具链/端口）、依赖缺失，且无法用替代只读手段验证。
- **NOT_TESTED**：未执行（不得计入通过率）。

## 9. 故障注入与安全边界

允许：AIM 隔离环境内 pause/unpause 自有容器、重启自有进程、重置自有测试消费组 offset、删除**单个**自有会话的 Redis Key（有书面记录）。

禁止：全局 prune、删除卷、清空 Kafka/Mongo、操作非 AIM 容器、改动生产配置、对不确定归属资源做恢复操作。

## 10. 回滚方案

1. 代码回滚：`git -C aim-server checkout <上一提交>` 并重建二进制；本轮不推送远程。
2. 部署回滚：保留独立 RPC 启动方式与原 `aim-rpc-all` 容器（stop 状态可 `up -d`）。
3. 数据回滚：测试账号按前缀删除；不恢复快照（除非有明确备份与批准）。
4. 配置回滚：`aim-work\config` 保留 `.bak-*` 文件，可逐项还原。

## 11. 进入/退出条件

- 进入 G1–G5：服务在线；Docker 控制面恢复（G4/G5 需要）；测试账号准备完毕。
- 进入 G6：**SQ-01/SQ-02 已修复或风险书面接受**；备份与回滚脚本就绪；磁盘余量 ≥ 10 GB（当前 C 盘 4.6 GB，不满足，需先释放空间）。
- 退出：全部场景有结论；FAIL/BLOCKED 均有证据与责任人；输出系统测试报告。

## 12. 可立即执行 vs 需前置条件

| 可立即（只读/业务） | 需前置 |
|---|---|
| G1 全部、G2（除 Push）、G3、C5 单账号重连 | 多端需第二实例 |
| G4 需 MinIO 状态确认（Docker） | Docker 恢复 |
| G5 只读核对 + C7-01/02/03（协议幂等） | 可执行 |
| C7-07 Key 删除 | 需 Docker 且仅删单 Key |
| G6 全部 | Seq 修复/签字 + Docker + 磁盘 |
| G7 Android/iOS | 工具链 |

## 13. 预计执行阶段

1. 阶段 1（0.5 天）：G1 + 环境复核。
2. 阶段 2（1 天）：G2、G3。
3. 阶段 3（0.5 天）：G4。
4. 阶段 4（1 天）：G5 幂等/Seq 只读 + 协议注入。
5. 阶段 5（2–3 天）：G6 故障注入（门禁后）。
6. 阶段 6（并行）：G7 平台。
