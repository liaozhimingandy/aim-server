# AIM V1 冗余代码与历史遗留清理报告

## 1. 本轮实际删除

### 1.1 SDK 死代码 `syncMsgBySeqs`

- 文件：`aim-core-sdk/internal/interaction/msg_sync.go`
- 判定依据：全仓库 grep 无调用；方法为小写未导出，仅包内可用；无反射、无构建标签、无注册引用。
- 代码本身同时存在三处缺陷（详见 Bug 报告 B-04），修复成本高于保留价值，且实际同步走 `syncMsgBySeqs` 之外的 `pullMsgBySeqRange` 路径。
- 同时删除其唯一辅助函数 `splitSeqs`（删除后无引用）。

### 1.2 SDK 失效/误置测试

- `internal/third/log_test.go`：原测试硬编码 OpenIM 日志前缀与文件名列表，已与当前 `open-im-sdk-core.<date>` 命名不符；另一个 `TestName` 使用 `C:\Users\openIM\Desktop\protoc.zip` 这类开发机绝对路径且存在 `return` 后不可达代码。已重写为 `checkLogPath` 表驱动测试，删除机器相关用例。
- `msgtest/*_test.go`、`test/*.go`、`internal/third/file/file_test.go`：依赖真实 Server/外网地址，不适合作为默认单测。统一加 `//go:build integration`，保留测试代码，只在显式 `-tags integration` 时运行。
- `pkg/db/*_test.go`：sqlite 驱动依赖 CGO，加 `//go:build cgo`，属于正确的构建约束，不是跳过测试。

### 1.3 测试资产修正（非删除）

- `tools/yamlfmt/main_test.go`：原断言用 `reflect.DeepEqual` 比对整个 `yaml.Node`，实际 `Unmarshal` 返回 `DocumentNode`，且把合法的 `key:`（null 值）当成非法 YAML。改为按 Kind/Content 语义断言，并使用 `key: [` 作为非法样例。

## 2. 审计确认但未删除

| 对象 | 原因 | 建议 |
|---|---|---|
| Mongo 命名残留（`mgo` 变量、`MsgToMongo` 注释等，46 个 Go 文件） | 已无 `go.mongodb.org` 依赖，无实际读写；批量改名收益低、diff 噪音大 | 后续单独提交做纯改名 |
| `internal/third/file/file_test.go` 中的外网地址 | 测试本身可能仍有手工验证价值 | 保持 integration 标签 |
| `Client.ResetClient` | 属连接复用逻辑，直接删除会破坏重连 | 需重构，不在清理范围 |
| `openim-*.exe` 旧二进制（运行目录，非仓库） | 不属于仓库产物 | 由运维清理 |
| `migrations/0001..0004` | 已应用，禁止修改 | 只允许追加 `0005_*.sql` |

## 3. 依赖检查

- Server `go.mod` 无 Mongo 驱动；`third_party/aim-protocol`、`aim-tools` 为本地模块。
- SDK `go.mod` 仍直接依赖 `github.com/openimsdk/protocol v0.0.73-alpha.12` 与 `github.com/openimsdk/tools v0.0.50-alpha.80`，且模块路径未改名。属于“独立性不一致”，需单独立项处理，不能以清理为名直接替换依赖树。

## 4. 清理结果验证

- 两个仓库 `go build ./...`、`go vet ./...` 均通过。
- 删除后无新增未使用符号告警；未因清理改动任何对外协议或导出 API。
