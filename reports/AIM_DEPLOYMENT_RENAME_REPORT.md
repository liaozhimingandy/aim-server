# AIM 部署标识去 OpenIM 化与全流程回归报告

- 日期：2026-12-11
- 分支：`feature/postgresql-19-migration`
- 范围：把仓库与运行环境中残留的 `openim-*` 部署标识统一改为 `aim-*`，并在改名后重建全部服务、重启整栈、跑一遍端到端回归。

## 1. 改动清单

| 类别 | 改造前 | 改造后 |
| --- | --- | --- |
| 配置文件名 | `openim-api.yml` / `openim-rpc-*.yml` / `openim-msggateway.yml` / `openim-msgtransfer.yml` / `openim-push.yml` / `openim-crontask.yml` | `aim-api.yml` / `aim-rpc-*.yml` / `aim-msggateway.yml` / `aim-msgtransfer.yml` / `aim-push.yml` / `aim-crontask.yml` |
| 配置常量 | `OpenIM*CfgFileName` | `Aim*CfgFileName` |
| 环境变量前缀 | `IMENV_*`、`IMENV_OPENIM_*` | `AIMENV_*`、`AIMENV_AIM_*` |
| cmd 目录 | `cmd/openim-api`、`cmd/openim-msggateway`、`cmd/openim-msgtransfer`、`cmd/openim-push`、`cmd/openim-crontask`、`cmd/openim-cmdutils`、`cmd/openim-rpc/openim-rpc-*` | `cmd/aim-api`、`cmd/aim-msggateway`、`cmd/aim-msgtransfer`、`cmd/aim-push`、`cmd/aim-crontask`、`cmd/aim-cmdutils`、`cmd/aim-rpc/aim-rpc-*` |
| 二进制/进程名 | `openim-*.exe` | `aim-*.exe` |
| 日志/进程名前缀 | `openim-service-log`、`openim-crontask` label | `aim-service-log`、`aim-crontask` label |
| 运行时配置目录 | `aim-work\config\openim-*.yml` | `aim-work\config\aim-*.yml` |
| 启动脚本 | `start-aim.ps1` 中 openim 服务列表、单实例启动 | 改为 aim 服务列表，并为 api/msggateway 追加 `-i 1` 第二实例（10102/10101 端口） |

替换覆盖 `.go/.yml/.yaml/.md/.sh/.ps1/.bat` 共 21 个文件，另含 12 个 `git mv` 目录重命名与 12 个配置文件重命名，合计 228 个变更条目。

有意保留（不影响运行，属于上游社区/法务文本）：

- 各源文件 Apache-2.0 许可头中的 `Copyright © 2023 OpenIM`。
- `.github/ISSUE_TEMPLATE/*` 中指向 openim 社区仓库/Slack 的链接。
- `third_party/aim-protocol` 中 15 个 `*.pb.go` 的 `rawDesc` 二进制描述符内 `go_package` 字符串（需 protoc 重生成才能彻底消除，不影响导入）。

## 2. 运行侧落地

1. `go build -p 2 ./...` 全仓库通过（exit 0）。
2. 逐个重建 12 个二进制到 `aim-work\bin`：`aim-api`、`aim-msggateway`、`aim-msgtransfer`、`aim-push`、`aim-crontask`、`aim-rpc-{auth,conversation,friend,group,msg,third,user}`。
3. 旧进程停止方式：`Stop-Process`/`taskkill` 在本机会卡住，改用 `Get-CimInstance Win32_Process -Filter "Name LIKE 'openim-%'" | Invoke-CimMethod -MethodName Terminate`，13 个旧进程全部 `ReturnValue=0`，残留 0。
4. 用 `start-aim.ps1` 拉起 11 个服务 + api/msggateway 第二实例（`-i 1`），端口全通：10002/10102、10001/10101、10140/10401、10170、10200/10220/10240/10260/10280/10300/10320。
5. 所有 `aim-*.err.log` 为空。

## 3. 端到端回归结果（新二进制、新命名）

| 阶段 | 结果 | 关键证据 |
| --- | --- | --- |
| `-stage idem` | PASS | 3 轮回放同一 clientMsgID → serverMsgID 一致；5 并发同 clientMsgID → uniqueServerMsgID=1 |
| `-stage dup` | PASS | 同 clientMsgID 两次发送 serverMsgID 相同；存储层按设计不做 clientMsgID 幂等（OBSERVED） |
| `-stage offline` | PASS | 离线消息异步落库 seq 303→304；重连 1002 区间补拉成功 |
| `-stage media` | PASS | 1MB 文件接收端下载成功；图片消息 seq=305 拉取并 HTTP 200（1474 字节）；文件消息 seq=306 |
| `-stage reconnect` | PASS | 断连重连后 1001 拉取成功，会话数 10→10 |

PostgreSQL 侧：`msg_idempotency` 中 `status='PERSISTED'` 记录由 47 增至 60，与 idem 阶段新增写入一致。

## 4. 遗留

- 消息运行时仍写 Mongo 文档模型（`messages` 表仍为 106 行未增长），PG 迁移整体状态维持 PARTIAL，本次只做命名与回归，不改变存储路径。
- `docker-compose.yml` 中 service 名未改（仅本地手工栈使用），如需容器化部署再统一。
