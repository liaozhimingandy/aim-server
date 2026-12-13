# AIM 依赖内置与品牌化报告（openimsdk → aim-im）

目标：把原先通过 Go module 远程依赖的 `github.com/openimsdk/*` 源码落到本仓库内，导入路径统一改为 `github.com/aim-im/*`，避免后续调整受上游模块版本牵制。

## 1. 内置的模块

| 原模块 | 内置位置 | 新模块路径 | 体积 |
|---|---|---|---|
| `github.com/openimsdk/tools@v0.0.50-alpha.106` | `third_party/aim-tools` | `github.com/aim-im/aim-tools` | 244 文件 / 0.7MB |
| `github.com/openimsdk/protocol@v0.0.73-alpha.18` | `third_party/aim-protocol` | `github.com/aim-im/aim-protocol` | 82 文件 / 1.9MB |
| `github.com/openimsdk/gomake@v0.0.15-alpha.5` | `third_party/aim-gomake` | `github.com/aim-im/aim-gomake` | 29 文件 / 0.5MB |

主模块路径同步改为 `github.com/aim-im/aim-server/v3`。

`go.mod` 使用本地 replace，构建不再访问这三个模块的网络版本：

```text
require (
	github.com/aim-im/aim-protocol v0.0.0
	github.com/aim-im/aim-tools v0.0.0
	github.com/aim-im/aim-gomake v0.0.0
)

replace (
	github.com/aim-im/aim-protocol => ./third_party/aim-protocol
	github.com/aim-im/aim-tools => ./third_party/aim-tools
	github.com/aim-im/aim-gomake => ./third_party/aim-gomake
)
```

`go.sum` 中 `openimsdk` 条目已为 0 条。

## 2. 导入路径替换范围

共改写 436 个文件，四类前缀整体替换：

- `github.com/openimsdk/open-im-server/v3` → `github.com/aim-im/aim-server/v3`（236 个 Go 文件引用）
- `github.com/openimsdk/tools` → `github.com/aim-im/aim-tools`（210 个文件）
- `github.com/openimsdk/protocol` → `github.com/aim-im/aim-protocol`（130 个文件）
- `github.com/openimsdk/gomake` → `github.com/aim-im/aim-gomake`（2 个文件，magefile 构建脚本）

第三方模块内部的自引用（如 tools 里的 `github.com/openimsdk/tools/db/mongoutil`）同样改写为 `github.com/aim-im/aim-tools/db/mongoutil`。

用户举例的 `github.com/openimsdk/tools/db/redisutil` 现在为 `github.com/aim-im/aim-tools/db/redisutil`，源码在 `third_party/aim-tools/db/redisutil`，可直接本地修改。

## 3. 关键坑（已修复）

`protocol` 里的 `*.pb.go` 是 protoc-gen-go 生成的代码，其中的 `rawDesc` 是**长度前缀编码的二进制描述符字符串字面量**，里面含有 `go_package` 字符串 `github.com/openimsdk/protocol/...`。

第一轮朴素全文替换把这段字面量也改了，导致描述符长度前缀与实际字节数不一致，服务启动即 panic：

```text
panic: runtime error: slice bounds out of range [-4:]
google.golang.org/protobuf/internal/filedesc.(*File).unmarshalSeed
github.com/aim-im/aim-protocol/errinfo.file_errinfo_errinfo_proto_init()
```

修复方式：重新从模块缓存复制 30 个 `*.pb.go`，只改导入语句等普通行，跳过 rawDesc 的字符串拼接行（`^\s*".*\\x`）。描述符里的 `go_package` 保留原值，不影响 Go 侧包路径与注册。

后续如需彻底改掉描述符内的字符串，必须用 `protoc` 重新生成，不能文本替换。

## 4. 验证

| 项目 | 结果 |
|---|---|
| `go build -p 1 ./...` | PASS（全仓库编译通过） |
| `go build ./cmd/...` | PASS |
| 全仓库残留 `github.com/openimsdk` 的 Go 引用 | 0（仅剩 4 处外链 URL 文案：`test/e2e` 下载地址、`tools/infra` 打印的仓库地址） |
| `go.mod` / `go.sum` 中 `openimsdk` 条目 | 0 |
| msg rpc 重新编译并启动 | PASS（`postgres storage enabled, serverVersion 19.0`） |
| msgtransfer 重新编译并启动 | PASS |
| harness 幂等回归（3 轮重放 + 5 并发） | PASS（同一 clientMsgID 返回同一 serverMsgID） |

未重启的其它服务（api/gateway/push/rpc-auth 等）仍运行重命名前的二进制；它们的功能代码与重命名后完全一致，且全部入口已编译通过。由于进程句柄被占用，本轮未做整套替换重启，留待下次统一停机窗口。

## 5. 未改动项

- `aim-api.yml` / `aim-rpc-*.yml` 等配置文件名、`aim-*` 进程名、`AAIMENV_*` 环境变量前缀、compose 服务名仍保留 upstream 命名。这些是部署契约，改动会破坏现有启动脚本与客户端配置，未在本轮一并处理。
- SDK 仓库（`aim-core-sdk`）仍是独立模块，其自身 `openimsdk` 依赖未处理。
- `test/e2e` 与 `tools/infra` 中的 GitHub URL 属外链文案，不影响构建。
