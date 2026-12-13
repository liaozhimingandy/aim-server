# AIM 质量基线报告

- 建立时间：2026-12-12
- 目的：固定治理前的真实状态，区分“原有失败”和“本轮引入”。

## 1. Git 基线

| 仓库 | 分支 | 基线 HEAD | 工作区 |
|---|---|---|---|
| aim-server | `quality/code-audit` | `3cb84566` | 干净 |
| aim-core-sdk | `quality/code-audit` | `b55b34ed` | 仅 1 个未跟踪日志文件 `test/open-im-sdk-core.2026-12-11`（未动） |

未提交内容未覆盖、未清理、未回滚；治理提交：

- Server：`3beb0eb4`
- SDK：`216100d0`

## 2. 工具链

- `go version`：go1.24.x（`GOTOOLCHAIN=local`）
- `CGO_ENABLED=0`；本机 MinGW 32 位，无法使用 `-race`
- `GOPROXY=off`（离线），因此无法运行 `govulncheck` 或升级依赖
- Server 构建 `-p 1`（否则 msggateway 链接 OOM）

## 3. 基线结果

### 3.1 编译

| 仓库 | 结果 |
|---|---|
| Server | PASS |
| SDK | PASS |

### 3.2 `go vet`

- Server：PASS
- SDK：**FAIL，2 条**
  1. `internal/interaction/msg_sync.go:627:69`：`log.ZError` 复制含 `sync.Mutex` 的 `sdkws.PullMessageBySeqsReq`。
  2. `msgtest/module/msg_sender.go:63:2`：未导出字段 `sendTime` 带 json tag。

### 3.3 单元测试

Server：

- 首次运行仅 `tools/yamlfmt` FAIL：
  - `Test_fetchYaml/Valid_YAML` 期望返回 `MappingNode`，实际 `yaml.Unmarshal` 返回 `DocumentNode`。
  - `Test_fetchYaml/Invalid_YAML` 使用 `key:` 作为非法输入，但它是合法 YAML（null 值）。
- 其余包 PASS。

SDK：

- `pkg/db`：BUILD FAIL（CGO disabled + sqlite 驱动）。
- `internal/third`：FAIL（日志前缀断言过期；`TestName` 使用开发机绝对路径）。
- `msgtest`：FAIL（默认管理员 `openIMAdmin` 与 AIM 服务端 `imAdmin` 不一致；且 GetServerTime 未带 token）。
- `test`：FAIL（依赖真实服务与登录，TestMain panic）。
- `internal/third/file`：FAIL（访问外部地址 `203.56.175.233`）。

### 3.4 端到端（治理前）

上一轮记录为 11 个 stage 全 PASS。本轮复跑时，容器（PG/Redis/Kafka）处于停止状态，启动后重新验证。

## 4. 归因

| 失败 | 归因 | 是否本轮引入 |
|---|---|---|
| SDK vet 2 条 | 代码缺陷 | 原有 |
| yamlfmt 断言 | 测试过期 | 原有 |
| SDK pkg/db | 环境（CGO） | 原有 |
| SDK integration/msgtest | 测试配置漂移 + 缺少 token | 原有 |
| SDK test 包 | 测试依赖真实环境 | 原有 |
| offline post=0 | Redis Seq 错误修改 | **本轮引入，已回滚** |

## 5. 基线处理

- 能明确修复的代码/测试缺陷已修复（见 Bug 报告）。
- 依赖真实环境与 CGO 的测试通过构建标签隔离，未删除、未降低断言。
- 无法执行的项在测试报告中标记 BLOCKED / NOT_TESTED。
