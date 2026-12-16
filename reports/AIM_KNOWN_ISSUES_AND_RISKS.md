# AIM 已知问题与风险清单（AIM_KNOWN_ISSUES_AND_RISKS）

- 记录时间：2026-12-11
- 基线：SDK `5f8f206f`，Server `8258b8b1`（均 v0.1.0）
- 说明：本文只列有实际证据确认的问题；设计文档中的计划功能不计入“已实现”。

## 一、消息可靠性

| ID | 问题 | 级别 | 证据 | 影响 | 建议 |
|---|---|---|---|---|---|
| R-01 | Seq 高水位与消息持久化不一致 | 高 | 会话 `si_aim_sdk_a_aim_sdk_b`：`seq` 文档 `max_seq=102`，消息集合 `doc_id=...:0` 有效消息最大 seq=52（仅 1..5、52），其余 94 条为 null 空洞 | 无法证明 6..51 这些已分配 Seq 从未被持久化使用；“绝不复用”不能强断言 | 增加“已分配未持久化”的审计与告警；明确空洞是否合法；必要时引入 allocated 区间记录 |
| R-02 | conversation 文档 `max_seq` 未同步 | 中 | `conversation` 集合该会话 `max_seq=0`，而实际消息 seq 到 52+ | 会话列表排序/未读数/同步可能依赖该字段，存在显示与拉取不一致 | 核对会话 max_seq 更新链路（msgtransfer → conversation） |
| R-03 | 幂等“写库成功但响应失败”路径未精确验证 | 中 | 仅做了 Mongo 暂停（请求超时）与重新发送，未构造写入成功后应答丢失的注入 | 极端情况下重试是否复用原 Seq 未实测 | 增加故障注入：写库成功后丢响应，再重试同 ClientMsgID |
| R-04 | 多分区消费确认仅沿用旧结论 | 中 | 本轮 Kafka toMongo 为 1 分区，未重做双分区注入 | 双分区确认隔离在本基线未重新证明 | 在系统级测试阶段重跑 P0.7-C 双分区注入 |
| R-05 | DLQ / 恢复扫描未实现 | 中 | 代码中无完整 DLQ 实现 | 消费持续失败时无自动恢复通道 | 按计划单独立项，不在本轮范围 |
| R-06 | 群聊旧用例失败 | 低 | `-stage group`（g_p06 已解散）、`-stage multi`（用户已存在）FAIL | 属测试数据状态，不是代码缺陷 | 用新建群 `g_aim_base_1` 重新覆盖群用例 |

## 二、构建与测试基线

| ID | 问题 | 级别 | 证据 | 影响 |
|---|---|---|---|---|
| B-01 | 无 64 位 C 编译器 | 中 | MinGW gcc 6.3 仅 32 位，`CGO_ENABLED=1 go build ./...` 报 64-bit mode 未编译 | 64 位 CGO 构建与 sqlite 相关测试无法在本机执行；需 32 位或补装 64 位工具链 |
| B-02 | SDK `go vet` 2 处告警 | 低 | `msg_sync.go:627` copylocks；`msg_sender.go:63` structtag | 静态检查不通过（继承缺陷） |
| B-03 | SDK 5 个测试包 FAIL | 中 | `internal/third`、`internal/third/file`、`msgtest`、`pkg/db`、`test` | 含基线缺陷与环境依赖，不能宣称全绿 |
| B-04 | Server `go vet` 3 类问题 | 低 | `cron_test.go` 签名、mgo friend/group bson.E、redis `ClusterMode` | 其中两处直接导致测试构建失败 |
| B-05 | Server 5 个测试包 FAIL | 中 | config、cache/redis、database/mgo、yamlfmt、internal/tools | 基线缺陷 + 硬编码外部地址 |
| B-06 | Kafka 消费组 Offset 未采集 | 低 | broker 单监听器 19194，容器内 CLI bootstrap 失败 | 无法提供 offset 证据，仅以 Mongo 落库间接验证 |
| B-07 | Android/iOS/WASM 未构建 | 中 | 无 NDK/Xcode/wasm 执行记录 | 平台兼容性不能宣称 |

## 三、媒体与部署

| ID | 问题 | 级别 | 说明 |
|---|---|---|---|
| M-01 | MinIO 为本地镜像 `aim/minio:local`，非上游官方镜像 | 低 | 离线环境无法拉取官方镜像；功能验证通过，但版本可追溯性弱 |
| M-02 | 媒体错误处理仅协议级覆盖 | 低 | 上传失败/对象不存在/无权限沿用上一阶段结论，本轮未重新注入 |
| D-01 | RPC 整合容器 `aim-rpc-all` 当前为 stop 状态 | 低 | 本轮联合测试改用 11 个原生进程；容器保留可回滚 |
| D-02 | 双端口兼容配置（10002/10102 等）属测试临时配置 | 低 | 位于 `aim-work\config`，未进入仓库默认配置 |

## 四、项目独立化

| ID | 问题 | 级别 | 说明 |
|---|---|---|---|
| P-01 | module path / 包名 / 二进制名仍为 openim | 低 | 有意保留，改名影响面大，需单独立项评估 |
| P-02 | SDK 的 AGPL-3.0 义务 | **高（法律）** | 闭源商业分发需履行 AGPL 义务；本轮仅保留 LICENSE/NOTICE，未改变许可证 |
| P-03 | `docs/upstream/` 中 CHANGELOG 软链目标缺失 | 低 | 不影响构建，属文档完整性问题 |
| P-04 | SDK 仓库含 `.DS_Store`、`identifier.sqlite` 基线遗留 | 低 | 未删除，避免改变基线判定 |

## 五、Go/依赖

| ID | 问题 | 说明 |
|---|---|---|
| G-01 | 依赖离线化 | `GOPROXY=off`，依赖全部来自本地 `gomodcache`；新环境首次构建需可联网或预置缓存 |
| G-02 | `go mod tidy` 未执行 | 按约束未在源/新仓库直接 tidy，避免未经审查改动依赖 |

## 六、对进入系统级测试的阻塞判断

会阻塞：R-01、R-03、R-04（可靠性证据不足）；B-07（平台未验证）；P-02（法律决策）。
不阻塞但需记录：R-02、B-02~B-06、M-01、D-01、P-01。
