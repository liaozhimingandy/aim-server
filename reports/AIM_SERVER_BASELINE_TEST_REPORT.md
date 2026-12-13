# AIM Server 基线测试报告（AIM_SERVER_BASELINE_TEST_REPORT）

- 执行时间：2026-12-11（UTC+8）
- 仓库路径：`D:\temp\im\workspace\aim-server`
- Git：`main`，Commit `8258b8b1918ca9c3c112eee1ad4bba1724010273`，tag `v0.1.0`，无 remote
- Go：`go1.24.6 windows/amd64`；模块 `github.com/openimsdk/open-im-server/v3`（go 1.22.7）
- 环境变量同 SDK：`GOFLAGS=-mod=mod GOPROXY=off GOSUMDB=off GOMODCACHE/GOCACHE` 指向 `D:\temp\im\tools`
- 日志：`aim-work\srv-build.log`、`srv-vet.log`、`srv-test.log`

## 1. 构建

| 命令 | 结果 |
|---|---|
| `CGO_ENABLED=0 go build ./...` | **PASS**（`srv-build.log` 为空，退出码 0） |

12 个服务入口全部从新仓库构建成功并产出到 `aim-work\bin\`：

| 入口 | 产物 | 大小 |
|---|---|---|
| aim-api | `aim-api.exe` | 90.2 MB |
| aim-msggateway | `aim-msggateway.exe` | 94.7 MB |
| aim-msgtransfer | `aim-msgtransfer.exe` | 99.1 MB |
| aim-push | `aim-push.exe` | 98.3 MB |
| crontask | `crontask.exe` | 86.4 MB |
| auth-rpc | `auth-rpc.exe` | 待测运行验证 |
| user-rpc / friend-rpc / group-rpc / conversation-rpc / msg-rpc / third-rpc | 各自 exe（93–109 MB） | 均启动成功 |

## 2. 静态检查

`go vet ./...` → **FAIL**（继承缺陷，本轮未改代码）：

| 位置 | 问题 |
|---|---|
| `internal/tools/cron_test.go` | 调用 `kdisc.NewDiscoveryRegister` 参数不匹配（构建失败） |
| `pkg/common/storage/database/mgo/friend.go:58`、`group.go:51` | 未加键的 `bson.E` 复合字面量 |
| `pkg/common/storage/cache/redis/online_test.go:29` | `config.Redis` 无 `ClusterMode` 字段 |

## 3. 单元测试

`go test ./...`（`srv-test.log`，15.4 KB）：大量包 PASS，**5 个包 FAIL + 1 个构建失败**。

FAIL 明细：

| 包 | 失败项 | 原因 | 归类 |
|---|---|---|---|
| `internal/tools` | build failed | `cron_test.go` 调用签名不匹配（同 vet） | 基线缺陷 |
| `pkg/common/config` | `TestLoadOpenIMRpcUserConfig`、`TestLoadOpenIMThirdConfig` | 测试依赖仓库外配置样本，断言失败 | 基线缺陷/环境 |
| `pkg/common/storage/cache/redis` | build failed | 引用不存在的 `ClusterMode` 字段 | 基线缺陷 |
| `pkg/common/storage/database/mgo` | `TestName10` | 硬编码连接 `172.16.8.48:37017`，本环境不可达，panic | 环境依赖 |
| `tools/yamlfmt` | `Test_fetchYaml` | 解析结果断言与当前实现不符 | 基线缺陷 |

PASS 代表包（片段）：`internal/msggateway`、`pkg/apistruct`、`pkg/common/cmd`、`pkg/common/convert`、`pkg/localcache`（153s）、`pkg/tools/batcher`、`test/e2e`、`test/e2e/framework/*`、`tools/ncpu`。

> 注：`test/e2e` 的 PASS 是本包内既有测试，不包含本轮新增真实链路验证；真实链路见积分报告。

## 4. 服务入口与配置检查

| 项 | 结果 |
|---|---|
| 静态服务发现（`enable: static`） | PASS：7 RPC + gateway 双实例全部按配置地址注册成功 |
| 七个 RPC 监听端口（10200/10220/10240/10260/10280/10300/10320） | PASS：全部 LISTEN |
| api 双端口（10002、10102）、gateway WS（10001/10101）、gateway gRPC（10140/10401） | PASS |
| push（10170）、msgtransfer | PASS（进程存活、消费正常） |
| MongoDB（`yourim-p06-mongo`，mongo:7.0，宿主 37117） | PASS |
| Redis（`yourim-p06-redis`，redis:7-alpine，宿主 16479） | PASS |
| Kafka（`yourim-p06-kafka`，apache/kafka:3.9.0，宿主 19194） | PASS（生产/消费正常）；消费组 Offset 查询 NOT_TESTED（单监听器 19194，容器内 CLI 无法 bootstrap） |
| MinIO（`yourim-p06-minio`，`aim/minio:local`，10005/10006） | PASS，图片/文件上传下载实测成功 |
| 进程启动/优雅关闭 | PASS（`start-aim.ps1` 统一启动 11 进程；停止按 PID 结束） |
| 七服务 RPC 由 API 调用 | PASS（注册/登录/好友/会话/消息链路实测，见积分报告） |

## 5. 结论

- Server 在新仓库中可独立构建出全部 12 个入口。
- 服务发现、端口、RPC 调用、消息链路实际跑通。
- 单元测试与 vet 的失败项均为基线继承缺陷或环境依赖，本轮未授权修代码，未隐藏失败。
- 详细的联合测试结果见 `AIM_INTEGRATION_BASELINE_TEST_REPORT.md`。
