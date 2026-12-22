# AIM 服务端 RTC（通话）实现

AIM 服务端此前**没有任何通话业务代码**：`internal/api/router.go` 无 `/rtc/*` 路由，`pkg/rpcli/rtc.go` 只是未被调用的 OpenIM 风格 RPC 适配，协议里只有 `GetJoinTokenReq/Resp` 等定义。本次在 AIM 自身架构上补齐，不依赖 OpenIM 上游。

## 组成

| 文件 | 作用 |
| --- | --- |
| `internal/rtc/service.go` | 通话状态权威：发起/接听/拒绝/取消/挂断、忙碌判定、超时清扫 |
| `internal/rtc/token.go` | 参与者校验 + 手写 HS256 JWT 签发 LiveKit Token（不引入 LiveKit 依赖） |
| `internal/api/rtc.go` | HTTP 接口、错误码映射、请求/响应结构 |
| `internal/api/router.go` | 注册 `/rtc` 路由组 |
| `pkg/common/config/config.go` | 新增 `config.RTC` 结构 |
| `pkg/common/cmd/constant.go` / `api.go` | 新增 `aim-rtc.yml` 配置文件名与加载 |
| `config/aim-rtc.yml` | RTC 配置（enabled / LiveKit URL / Key / Secret / 超时） |
| `pkg/common/storage/database/pg/migrations/0006_rtc_calls.sql` | `rtc_calls` 表与索引 |

## 数据表（迁移 0006）

```sql
rtc_calls(
  call_id TEXT PRIMARY KEY,
  room_name TEXT NOT NULL,
  call_type SMALLINT,          -- 1=audio 2=video
  caller_id / callee_id / caller_device / callee_device TEXT,
  state SMALLINT,              -- 1 initiating / 2 ringing / 3 connected / 4 ended / 5 rejected / 6 cancelled / 7 failed
  end_reason TEXT,
  create_time / update_time / answered_time / end_time BIGINT
)
```

索引：`(callee_id,state,create_time)`、`(caller_id,state,create_time)`。迁移随服务启动由 `pg.DB.Migrate` 执行。

## 状态与并发

- 同一用户双方存在 1/2/3 状态通话时，新发起返回 `ErrCallBusy`（1604）。
- 所有状态推进走同一条带条件的 UPDATE：`WHERE call_id = $9 AND state IN (1,2,3)`；`RowsAffected()==0` 时回读最新状态，已终结则返回 `ErrStateConflict`（1602）。重复接听、重复挂断因此天然幂等。
- 后台 sweeper 每 5 秒把 `state IN (1,2) AND create_time < now - timeout` 置为 `Failed('timeout')`，避免振铃永久挂起。

## HTTP 接口（全部 POST，`token` 头鉴权）

| 路径 | 说明 |
| --- | --- |
| `/rtc/start_call` | `{calleeID, callType, deviceID}` → `{call}` |
| `/rtc/accept_call` | `{callID, deviceID}` → `{call, join}`（接听后立即签 Token） |
| `/rtc/reject_call` | `{callID, reason}` → `{call}` |
| `/rtc/cancel_call` | `{callID}` → `{call}` |
| `/rtc/end_call` | `{callID, reason}` → `{call}` |
| `/rtc/get_call_state` | `{callID}` → `{call}` |
| `/rtc/get_incoming_calls` | `{}` → `{calls}`（仅 ringing/initiating，最多 20 条） |
| `/rtc/get_token` | `{callID, deviceID}` → `JoinToken` |

错误码：1601 不存在 / 1602 状态冲突 / 1603 无权限 / 1604 双方占用 / 1605 已结束 / 1606 未启用 / 1607 参数缺失。

## Token 安全

- LiveKit API Secret 只在服务端；`config/aim-rtc.yml` 的连接信息与密钥统一由 `RTC_*` 环境变量注入（`RTC_LIVEKITURL`、`RTC_LIVEKITAPIURL`、`RTC_LIVEKITAPIKEY`、`RTC_LIVEKITAPISECRET`），配置文件中不保存真实地址或密钥，也不进客户端。
- Token claims：`exp`（TTL，默认 600s）、`nbf`（提前 10s）、`iss`=API key、`sub`=`<userID>_<deviceID>`、`video.room`=本次通话 room（`<prefix>-<callID>`）、`roomJoin/canPublish/canSubscribe/canPublishData=true`。
- room 与参与者由服务端绑定；客户端无法自选 room，也无法为非参与者取 Token（`ErrNoPermission`）。
- key/secret 缺失时直接 `ErrRTCDisabled`，不签发任何 token（否则任何人都能伪造）。

## 多设备与身份

`participant_identity = userID_deviceID`（空格、冒号、斜杠替换为下划线；deviceID 为空按 `default`）。同一设备重连 identity 不变，同一账号多设备是不同参与者，便于后续接入"多设备同时接听"策略。

## 已验证（本地真实环境）

- 迁移建表成功；`start_call → accept_call → get_token → end_call` 全链路 errCode=0；
- 接听返回 `roomName=aim-<callID>`、`identity=probe_b_dev-b`、JWT 332 字节；
- 重复挂断返回 1602（幂等不产生脏数据）；
- 单测覆盖 identity 稳定性/清洗、JWT 签名与 claims、callID 唯一性、活跃状态判定。
