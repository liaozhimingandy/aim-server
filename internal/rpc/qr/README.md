# QR 邀请凭证模块

`internal/rpc/qr` 是 AIM Server 的 QR 邀请凭证 RPC 模块，提供好友/群组二维码邀请凭证的创建、解析、接受、撤销与列表能力。模块按现有 `user / group` 等 RPC 的目录约定组织：

- `internal/rpc/qr`：独立 gRPC 服务 `aim-rpc-qr` 的业务实现、好友/群组 RPC 适配与邀请凭证据。
- `internal/api/qr.go`：`aim-api` 网关中的 `/qr/*` HTTP 路由，直接通过 `pbqr.QRClient` 调用 gRPC。
- `pkg/common/storage/{model,database,database/pg}`：邀请凭证模型、数据访问接口与 PostgreSQL 实现，复用共享连接池和事务封装。
- `pkg/common/storage/{cache,cache/redis,cache/cachekey}`：个人邀请明文 Token 缓存，生产环境使用既有 Redis，多实例共享且重启不丢失。

> 网关不直接访问 QR 数据库，也不在 `aim-api` 进程内执行业务；所有 QR 请求均通过 gRPC 调用 `aim-rpc-qr`。协议定义位于 `third_party/aim-protocol/qr/qr.proto`。

## 1. 模块目录

```text
internal/rpc/qr/
├── README.md                 # 本文档
├── qr.go                     # RPC 服务装配、配置、gRPC 方法
├── options.go                # Options、业务契约与公开资料类型
├── service.go                # 凭证创建/解析/撤销/列表与补偿逻辑
├── friend.go                 # 好友邀请接受流程
├── group.go                  # 群邀请创建与接受流程
├── adapters.go               # 复用 friend/user/group gRPC 的适配器
├── convert.go                # 内部模型与 protobuf 转换
├── token_store.go            # 无 Redis 时的进程内 Token 缓存兜底
└── protocol/                 # Token 生成/哈希、邀请链接解析
```

相关外部位置：

| 位置 | 作用 |
| --- | --- |
| `internal/api/qr.go` | 网关侧 `QRApi`，直接调用 `pbqr.QRClient` |
| `cmd/aim-rpc/aim-rpc-qr/` | 独立 RPC 进程入口 |
| `pkg/common/cmd/qr.go` | `aim-rpc-qr` 启动命令与配置加载 |
| `pkg/rpcli/qr.go` | 网关侧 QR gRPC 客户端构造 |
| `third_party/aim-protocol/qr/` | protobuf 协议定义与生成代码 |
| `pkg/common/storage/model/qr.go` | `InviteCode`、`InviteUsage` 与枚举 |
| `pkg/common/storage/database/qr.go` | `database.Invite` 存储接口 |
| `pkg/common/storage/database/pg/qr.go` | PostgreSQL 实现与事务/咨询锁 |
| `pkg/common/storage/cache/qr.go`、`cache/redis/qr.go` | Token 缓存接口与 Redis 实现 |
| `config/aim-rpc-qr.yml` | RPC / Prometheus 端口配置（Redis/PostgreSQL 复用共享配置） |
| `pkg/common/storage/database/pg/migrations/0015_qr_invite.sql` | 数据表迁移 |
| `pkg/common/servererrs/code.go`、`qr.go` | 错误码 1901–1910 与错误实例 |

## 2. 调用链

```text
HTTP 客户端
   │  token 头 + operationID 头（POST）/ token 头（GET）
   ▼
aim-api (/qr/*，internal/api/qr.go)
   │  Gin 鉴权中间件 → QRApi → pbqr.QRClient（gRPC metadata 透传 operationID/opUserID/platform）
   ▼
aim-rpc-qr（独立进程，gRPC :10340）
   │  qr.Server → qr.Service
   ├── friend/group gRPC ──▶ aim-rpc-friend / aim-rpc-group（好友关系与入群）
   ├── user gRPC ──────────▶ aim-rpc-user（公开资料）
   ├── PostgreSQL ─────────▶ 共享连接池 + 事务封装：im_invite_code / im_invite_usage
   └── Redis ──────────────▶ 个人邀请明文 Token 缓存（多实例共享）
```

- 服务发现在 `config/discovery.yml` 中以 `qr` 为键指向 `aim-rpc-qr` 地址；`share.yml` 的 `rpcRegisterName.qr` 必须为 `qr`。
- `operationID` 缺失时，QR 的 GET 查询接口会在网关侧生成一个并写入上下文；POST 接口仍要求客户端通过 `operationID` 请求头传入。
- 业务操作人身份由 `OpUserID` 上下文经 metadata 传到 `aim-rpc-qr`，RPC 服务从 `mcontext.GetOpUserID(ctx)` 读取，不信任请求体中的用户 ID。

## 3. 核心概念

### 3.1 Token 与邀请链接

- Token 使用 `crypto/rand` 生成 32 字节随机数，以 Base64URL（无填充）编码，长度 43 字符。
- 数据库只保存 `SHA256(token)` 的十六进制摘要（`code_hash`），不保存明文 Token。
- 统一邀请 URI 为 `/invite/{token}`；配置 `AIM_QR_BASE_URL` 后返回完整链接（例如 `https://example.com/invite/{token}`）。
- 解析接口同时兼容裸 Token、相对路径 `/invite/{token}`、完整 URL 以及带 query/fragment 的链接。

### 3.2 枚举

| 类型 | 值 | 说明 |
| --- | --- | --- |
| `invite_type` | `1` | 个人好友邀请，`target_id` 为创建者本人 userID |
| `invite_type` | `2` | 群组邀请，`target_id` 为目标 groupID |
| `status` | `1` | `active` 有效 |
| `status` | `2` | `revoked` 已撤销 |
| `status` | `3` | `expired` 已过期 |
| `status` | `4` | `exhausted` 次数已用尽 |
| `im_invite_usage.status` | `1/2/3` | `pending`（预占）/ `succeeded`（成功）/ `refunded`（已退还） |

`usage_limit = 0` 表示不限制使用次数；`expire_at = 0` 表示永不过期。

## 4. HTTP API

统一前缀 `/qr`，响应使用统一包装：

```json
{ "errCode": 0, "errMsg": "", "errDlt": "", "data": {} }
```

鉴权：

- POST 接口需要 `token` 与 `operationID` 请求头（除网关白名单外的全局规则）。
- `GET /qr/list` 需要 `token` 请求头；`operationID` 可选，缺省由网关生成。

### 4.1 接口一览

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/qr/friend/create` | 创建个人好友邀请；已有有效邀请时复用同一 Token |
| POST | `/qr/friend/refresh` | 撤销旧个人邀请并生成新 Token |
| POST | `/qr/group/create` | 创建群邀请（仅群主/管理员） |
| POST | `/qr/resolve` | 解析 Token/URI，返回目标公开资料与状态 |
| POST | `/qr/friend/accept` | 接受好友邀请（通过既有好友申请流程发起申请） |
| POST | `/qr/group/accept` | 接受群邀请（直接入群或进入审核流程） |
| POST | `/qr/revoke` | 撤销本人创建的邀请凭证 |
| GET | `/qr/list` | 分页查询本人创建的邀请凭证 |

### 4.2 创建个人邀请

`POST /qr/friend/create`，请求体可为空或 `{}`。返回示例：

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

- 个人邀请默认永久有效、无限次数、无需审核。
- 创建/刷新返回值中的 `token` 是唯一一次由接口返回明文 Token 的时机，客户端应缓存展示二维码。
- 同一创建者有有效个人邀请时：Redis 缓存命中则复用原 Token（`reused: true`）；缓存缺失（如 Redis 被清空）时会撤销旧邀请并轮换生成新 Token（`revoked_old` 为撤销数量）。

### 4.3 创建群邀请

`POST /qr/group/create`：

```json
{
  "group_id": "g_1001",
  "expire_at": 1797933600000,
  "expire_seconds": 0,
  "usage_limit": 20,
  "approval_required": false
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `group_id` | 是 | 目标群 ID |
| `expire_at` | 否 | 绝对过期时间（毫秒时间戳） |
| `expire_seconds` | 否 | 相对过期秒数；与 `expire_at` 不能同时设置 |
| `usage_limit` | 否 | 使用次数上限，`0` 表示不限制 |
| `approval_required` | 否 | 为 `true` 时强制走群主/管理员审核，即使群设置为直接入群 |

校验：群存在且未解散；创建者必须是群主或管理员；`expire_at` 必须晚于当前时间；`usage_limit`、`expire_seconds` 不得为负数。

### 4.4 解析邀请

`POST /qr/resolve`：

```json
{ "token": "<token 或邀请 URI>" }
```

也接受字段名 `uri`。返回：

```json
{
  "invite_type": 2,
  "group": {
    "group_id": "g_1001",
    "group_name": "研发群",
    "face_url": "",
    "notification": "",
    "introduction": "",
    "owner_user_id": "u_owner",
    "member_count": 8,
    "status": 1,
    "need_verification": 2
  },
  "approval_required": false,
  "expire_at": 1797933600000,
  "usage_limit": 20,
  "remaining_uses": 20
}
```

好友邀请返回 `user` 公开资料，`approval_required` 固定为 `false`；群邀请返回 `group` 公开资料，`approval_required` 为凭证配置或群验证策略的综合结果。`remaining_uses = -1` 表示不限次数。

### 4.5 接受邀请

好友：

`POST /qr/friend/accept`

```json
{ "token": "<token 或 uri>", "req_msg": "你好", "ex": "" }
```

返回：

```json
{ "status": "applied", "target_user_id": "u_a", "need_approval": true }
```

- 校验不能添加自己、已是好友、被拉黑（任一方）、已有待处理好友申请。
- 通过既有好友业务 `ApplyToAddFriend` 发起申请，不直接建立好友关系。

群组：

`POST /qr/group/accept`

```json
{ "token": "<token 或 uri>", "req_msg": "申请入群", "ex": "" }
```

返回 `status` 为 `joined`（直接入群）或 `pending_approval`（进入审核），同时返回 `group_id` 与 `need_approval`。

- 校验群未解散、不是群成员、未被群封禁、群成员数未达上限（默认 500，可通过 `AIM_QR_MAX_GROUP_MEMBERS` 调整）。
- 凭证 `approval_required=true` 时，向 `aim-rpc-group` 的 `JoinGroup` 传入 `Ex={"qr_force_approval":true}`，即使群设置为直接入群也会创建入群申请走管理员审核。
- 群设置为需要验证且凭证未要求直接入群时，同样进入入群申请流程。

### 4.6 撤销与列表

`POST /qr/revoke`：

```json
{ "id": 12 }
```

兼容字段 `invite_id`。只能撤销本人创建的邀请；撤销后旧 Token 解析返回 `1903 InviteRevoked`。

`GET /qr/list?page=1&page_size=20&invite_type=1&status=1`，返回：

```json
{ "total": 1, "list": [ { "id": 12, "invite_type": 1, "status": 1, "...": "..." } ] }
```

- `page` 默认 1，`page_size` 默认 20、最大 100。
- `invite_type` 可选 `1/2`；`status` 可选 `1/2/3/4`。
- 不返回 `code_hash`（模型字段带 `json:"-"`）。

## 5. gRPC 接口

协议见 `third_party/aim-protocol/qr/qr.proto`，服务名 `aim.qr.QR`，默认监听 `:10340`。

| 方法 | 说明 |
| --- | --- |
| `CreateFriendInvite` | 创建/复用个人好友邀请 |
| `RefreshFriendInvite` | 刷新个人好友邀请 |
| `CreateGroupInvite` | 创建群邀请 |
| `ResolveInvite` | 解析邀请 |
| `AcceptFriendInvite` | 接受好友邀请 |
| `AcceptGroupInvite` | 接受群邀请 |
| `RevokeInvite` | 撤销邀请 |
| `GetInviteList` | 分页查询邀请列表 |

请求不重复携带操作人 ID，除 `ResolveInvite` 外均从 gRPC metadata 中的 `opUserID` 取得当前登录用户；所有调用均需 `operationID`。网关 `internal/api/qr.go` 直接把 `*gin.Context`（携带 `operationID/opUserID/platform`）传给 `pbqr.QRClient`，由 gRPC Client Interceptor 透传 metadata；`pkg/rpcli.NewQRClient` 仅封装连接。

## 6. 数据库设计

迁移文件：`pkg/common/storage/database/pg/migrations/0015_qr_invite.sql`（PostgreSQL 19，启动迁移可自动执行）。

### 6.1 `im_invite_code`

邀请凭证主表：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `bigserial` | 主键 |
| `code_hash` | `varchar(64)` | `SHA256(token)`，唯一 |
| `invite_type` | `smallint` | `1` 好友 / `2` 群组 |
| `creator_user_id` | `text` | 创建者 |
| `target_id` | `text` | 好友为创建者 userID，群组为 groupID |
| `expire_at` | `bigint` | 过期时间（毫秒），`0` 永不过期 |
| `usage_limit` | `integer` | 次数上限，`0` 不限 |
| `usage_count` | `integer` | 已使用次数 |
| `approval_required` | `boolean` | 是否强制审核 |
| `status` | `smallint` | `1` active / `2` revoked / `3` expired / `4` exhausted |
| `created_at` / `updated_at` | `bigint` | 毫秒时间戳 |

索引：创建者+类型+状态、创建者+创建时间倒序、类型+目标+状态。

### 6.2 `im_invite_usage`

邀请使用审计与预占表，用于并发次数控制及失败补偿：`invite_id`、`code_hash`、`user_id`、`action`（`friend_apply` / `group_join` / `group_apply`）、`business_id`、`status`（pending/succeeded/refunded）、时间戳。

### 6.3 `im_group_ban`

为二维码入群校验保留的群封禁数据源（`group_id` + `user_id` 主键）。当前群管理模块尚未提供写入/封禁接口，正常情况下该表为空；`AcceptGroupInvite` 会查询该表，命中时返回 `1910 GroupMemberBanned`。

## 7. 一致性与并发控制

由于 `aim-rpc-qr` 与 `aim-rpc-friend` / `aim-rpc-group` 是独立进程，无法共享同一个数据库事务，模块采用“本地事务预占 + 跨 RPC 补偿”的 saga 思路：

1. 在 PostgreSQL 单事务中对邀请行执行 `SELECT ... FOR UPDATE`，原子检查状态/有效期/次数并 `usage_count + 1`，写入一条 `pending` 使用记录。
2. 预占成功后调用好友或群组 RPC。
3. 成功则标记使用记录 `succeeded`；明确失败则 `refunded` 并回退次数（若凭证此前因最后一次使用被标记 `exhausted`，退还后恢复 `active`，但不会恢复 `revoked`/`expired`）。
4. 超时等不确定失败：先回查好友关系/待处理申请或群成员关系，若业务已生效则按成功处理，否则退款。

并发控制：

- 个人邀请创建/刷新使用 PostgreSQL 事务级咨询锁（`pg_advisory_xact_lock(hashtextextended(...))`）跨实例串行化。
- 个人邀请明文 Token 缓存在 Redis（key `QR_FRIEND_TOKEN:{creatorUserID}`），支持多实例共享与服务重启后复用；Redis 异常时读写降级为缓存未命中并记录日志，不影响本次返回可用 Token。未配置缓存时（单元测试）使用进程内内存实现。
- 同一群入群、同一好友接受请求在 `aim-rpc-qr` 进程内通过互斥锁减少重复并发；次数扣减与退还本身由 PostgreSQL `SELECT ... FOR UPDATE` 事务保证跨实例原子性。
- 群成员数直接复用 `GetGroupPublicInfo` 返回的 `MemberCount`，避免额外的群组 RPC 往返。

## 8. 错误码

QR 专用错误码定义在 `pkg/common/servererrs/code.go`，实例在 `pkg/common/servererrs/qr.go`，业务代码直接复用 `servererrs` 中的错误实例。

| 错误码 | 错误名 | 场景 |
| --- | --- | --- |
| `1901` | `InviteNotFound` | Token 不存在 |
| `1902` | `InviteExpired` | 邀请已过期 |
| `1903` | `InviteRevoked` | 邀请已撤销 |
| `1904` | `InviteExhausted` | 使用次数已耗尽 |
| `1905` | `InviteNoPermission` | 非创建者撤销或非群主/管理员创建群邀请 |
| `1906` | `InviteTargetNotFound` | 好友/群目标不存在 |
| `1907` | `FriendRequestExists` | 已存在待处理好友申请 |
| `1908` | `GroupMemberExists` | 已是群成员 |
| `1909` | `GroupFull` | 群成员数量达到上限 |
| `1910` | `GroupMemberBanned` | 用户被群封禁 |

其余场景复用既有错误码：`1001` 参数错误/非法 Token、`1301` 不能添加自己、`1302` 被对方拉黑、`1304` 已是好友、`1201` 群不存在、`1204` 群已解散、`1101` 用户不存在、`1502` Token 无效等。

## 9. 配置与部署

### 9.1 服务配置

`config/aim-rpc-qr.yml`：

```yaml
rpc:
  registerIP:
  listenIP: 0.0.0.0
  autoSetPorts: false
  ports: [ 10340 ]
prometheus:
  enable: true
  ports: [ 12340 ]
```

需要同步的共享配置：

- `config/share.yml`：`rpcRegisterName.qr: qr`
- `config/discovery.yml`：`static.services.qr: [ "127.0.0.1:10340" ]`
- `start-config.yml`：`serviceBinaries` 增加 `aim-rpc-qr: 1`
- 单容器部署使用镜像内置的 `/aim-server/config/share.yml`（来自仓库根 `config/`），已包含 `rpcRegisterName.qr: qr`；入口脚本不再渲染 YAML，Compose 不挂载配置文件，由 Go 配置加载器读取镜像内置配置

环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `AIM_QR_BASE_URL` | 空 | 邀请链接基础地址；为空时返回相对路径 `/invite/{token}` |
| `AIM_QR_MAX_GROUP_MEMBERS` | `500` | 二维码入群校验的群成员上限 |
| `AIMENV_POSTGRES_*` | `postgres.yml` | 通过 `pkg/common/config/postgres_env.go` 覆盖数据库配置 |

数据库连接复用共享 `postgres.yml`（`pg.OpenShared`）与 `database/pg` 事务封装；Token 缓存复用共享 `redis.yml`（`redisutil.NewRedisClient`）。`migrateOnStart: true` 时启动会执行 `0015_qr_invite.sql`（幂等校验 checksum，已应用迁移不可修改）。

### 9.2 进程启停

`aim-rpc-qr` 启动方式与其它 RPC 相同：

```bash
./bin/aim-rpc-qr -c ./config
```

单容器 / `aim-mage` 部署由 `start-config.yml` 管理；容器镜像 `Dockerfile` 已包含 `aim-rpc-qr` 二进制拷贝。`aim-api` 启动时通过服务发现连接 `qr`，若 `discovery.yml` 缺少 `qr` 配置会直接启动失败。

## 10. 测试

本地 PostgreSQL 19 集成测试（使用独立 schema，结束后清理）：

```bash
export PATH="<go bin>:$PATH"
export AIM_PG_DSN="postgres://aim:aim123@127.0.0.1:15432/aim?sslmode=disable"
go test -p 2 ./internal/rpc/qr/... ./internal/api -count=1
```

覆盖内容：

- `internal/rpc/qr/protocol`：Token 生成/格式/哈希、非法 Token、邀请 URI 解析。
- `internal/rpc/qr`：真实 PostgreSQL 事务与并发测试（个人邀请复用与缓存缺失轮换、刷新/撤销/过期、次数限制与退款、群权限与审核、群满/封禁、并发抢次数、好友/入群重复提交、列表/撤销），以及 HTTP `QRApi` → gRPC → `qr.Server` → `qr.Service` → PostgreSQL 全链路与错误码透传。
- `internal/api`：GET `/qr/list` 鉴权与 `operationID` 注入回归测试。

## 11. 相关文档

- [服务目录](../../docs/SERVICE_CATALOG.md)
- [架构说明](../../docs/ARCHITECTURE.md)
- [配置说明](../../docs/CONFIGURATION.md)
- [部署文档](../../docs/DEPLOYMENT.md) / [部署指南](../../docs/DEPLOYMENT_GUIDE.md)
- [HTTP API 参考](../../docs/API_REFERENCE.md)