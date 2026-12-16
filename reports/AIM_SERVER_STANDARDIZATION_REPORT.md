# AIM Server 工程规范化与品牌清理报告

- 仓库：`D:\temp\im\workspace\aim-server`
- 分支：`main`，治理前 HEAD：`2abcf399`
- 工具链：Go 1.27.5，`CGO_ENABLED=0`
- 结论：`AIM_SERVER_STANDARDIZATION_PARTIAL_WAITING_FOR_ACCEPTANCE`
- **重要：本轮所有 Server 改动均未提交**（原因见第 6 节），改动全部留在工作区

## 1. 模块路径治理

| 项 | 内容 |
|----|------|
| 修改前 | `github.com/aim-im/aim-server/v3` |
| 修改后 | `aim/aim-server`（无版本后缀，AIM 内部模块路径） |
| 替换规模 | 287 个源文件、27560 处字符串（Go 源码 / 文档 / 脚本 / YAML / Dockerfile） |
| 文件变更总数 | 工作区 366 项（含用户既有 WIP，见第 6 节） |

验证结果：

| 检查 | 结果 |
|------|------|
| `go mod edit -json` 的 `Path` | PASS：`aim/aim-server` |
| `go list ./...` | PASS：97 个包全部解析 |
| `go build -p 2 ./...` | PASS（exit 0） |
| `go vet ./...` | PASS（exit 0） |
| 旧 import 残留（代码/配置/文档，排除 `_output`、`vendor`、`reports`） | 0 处 |

说明：

- 首次不带 `-p 2` 的 `go build` 在 Windows 上出现一次 `VirtualAlloc ... fatal error: out of memory`（本机内存压力，非代码问题），加 `-p 2` 后稳定通过。
- `replace` 仍指向 `./third_party/aim-protocol`、`./third_party/aim-tools`（独立子模块，不改名）；SDK 与 Server 各自独立解析，无交叉污染（两仓库 `go.mod` 中不存在对方模块依赖）。
- 构建产物：`_output/bin/platforms/linux/amd64/` 下 13 个服务二进制已按 `aim/aim-server` 模块路径重新构建（`-trimpath -ldflags "-s -w"`），逐个校验存在且体积正常（`aim-api` 66.4 MB 等）。

## 2. 品牌清理

现状核查：

- Go 源码非版权行的 OpenIM 品牌命中：0。
- `.github/workflows/*.yml` 的 `name:` 已是 `AIM Server Build` / `AIM Server CI` / `AIM Server Image Publish`。
- 环境变量前缀已是 `AIMENV_*`（历史重命名见 `AIM_DEPLOYMENT_RENAME_REPORT.md`：`IMENV_*`→`AIMENV_*`、`IMENV_OPENIM_*`→`AIMENV_AIM_*`）。
- 配置/脚本中剩余 108 处品牌词集中在：helm chart 文件头的 Apache 版权声明、`NOTICE`、`assets/logo*` 与 `assets/LICENSE`、`artifacts/` 旧构建产物内嵌字符串。前四类属法律/溯源必须保留，最后一类为未纳入版本管理的构建产物，未改动。

已清理：

| 位置 | 处理 |
|------|------|
| `README.md` / `README_zh_CN.md` | 新增「Go 模块路径：`aim/aim-server`」；修正文档指向（`docs/DEPLOYMENT.md` 已不存在 → `docs/README.md`）；删除多余空代码围栏 |
| `README.md` / `README_zh_CN.md` 镜像入口 | 原文写的 `aim-mage` 实际不存在，改为真实二进制 `aim-msggateway` |
| `CHANGELOG.md` | 原文件是坏软链（git mode `120000` 指向不存在的 `CHANGELOG\CHANGELOG.md`），已删除并写为真实的 AIM Server 变更日志 |
| `docs/README.md` | 模块路径表述改为 `aim/aim-server` |

必须保留（未改动）：helm chart 的 Apache-2.0 版权头、`NOTICE`、`assets/LICENSE`、`artifacts/` 中既有产物、所有第三方许可证文本。许可证未做任何更改。

待人工确认：`artifacts/local-linux-amd64/bin/*` 为历史构建产物，内含旧模块路径字符串；如确认不再需要可直接删除（本轮未动）。

## 3. 代码细节治理

- 本轮以模块路径与工程标识为主，Server 侧未发现"返回字符串 undefined/null 占位值"类真问题；`go vet` 全绿。
- `TODO/FIXME` 保留在历史注释中，未批量清理。
- 未改动错误码语义、消息协议、DB 结构、Seq/离线机制、LiveKit 流程。

## 4. 工程标准化

- 服务结构：`internal/{api,msggateway,msgtransfer,rtc,rpc,...}`、`pkg/`、`cmd/`、`config/`、`deployments/`、`scripts/` 职责保持原状，未重排目录、未合并服务。
- 配置：`config/*.yml` 字段与实际读取结构未改；环境变量前缀 `AIMENV_*` 保持不变。
- CI：工作流名称已是 AIM；模块路径替换已覆盖 workflow 中的构建参数。
- 文档：README 双语的模块路径、镜像入口、文档链接已与实际一致。
- 依赖：未升级、未新增、未删除任何依赖；`go.sum` 未变动。

## 5. 测试结果

| 检查 | 结果 | 说明 |
|------|------|------|
| `go build -p 2 ./...` | PASS | exit 0 |
| `go vet ./...` | PASS | exit 0 |
| 13 个 linux 服务二进制重建 | PASS | `_output/bin/platforms/linux/amd64/*` |
| 单元测试（20 个含测试包，`-count=1 -timeout 120s`） | PASS | `internal/api`、`internal/msggateway`、`internal/msgtransfer`、`internal/rtc`、`pkg/apistruct`、`pkg/common/{cmd,config,convert,discoveryregister,msgcontent,prommetrics}`、`pkg/common/storage/{cache/redis,database/pg}`、`pkg/common/webhook`、`pkg/localcache`(90.9s)、`pkg/localcache/{link,lru}`、`pkg/tools/batcher`、`tools/{ncpu,yamlfmt}` 全部 `ok` |
| `test/e2e`、`test/integration` | BLOCKED | Docker daemon 无响应（`docker version` 挂起），依赖的 postgres/redis/kafka/livekit 容器不可用，未执行 |
| `go test -race ./...` | BLOCKED | 本机 CGO 不可用（`cc1.exe: 64-bit mode not compiled in`） |
| Docker 镜像构建 | NOT RUN | Docker daemon 不可用 |
| 服务启动检查 / API 与消息链路回归 | NOT RUN | 同上；最近一次有效结果为 F7-C/F7-E 阶段记录，本轮未重跑，未伪造通过 |
| 配置解析 | PASS（单元级） | `pkg/common/config` 用例通过；未做全量 `config/*.yml` 装载验证 |

## 6. 变更记录

- 修改：287 个文件（import 替换为主，含 `go.mod`、README 双语、`docs/README.md`）。
- 删除：`CHANGELOG.md`（坏软链）已重建为真实文件，等价于"删旧增新"。
- 删除损坏构建产物（磁盘，非 Git 跟踪）：`_output/aim-api-patched`、`_output-p3/bin`、`_output-p4/bin`、`_output-p5/bin`。原因：早期的文本路径替换脚本误把无扩展名的二进制当文本改写，导致内嵌字符串被改、二进制损坏；这些目录均被 `.gitignore` 忽略，可用 `scripts/ci/build-binaries.sh` 重新生成。
- **Git 提交：未提交任何 Server 改动。** 原因：
  - 工作区存在 138 项用户未提交内容（RTC phase4/5 源码、docs 大规模重组删除、`internal/rtc/*` 未跟踪文件、migrations 0007–0010 等）。
  - 其中至少 17 个已修改文件（`internal/api/router.go`、`internal/rtc/service.go`、`internal/rpc/msg/send.go` 等）同时承载用户 WIP 与本次 import 替换，无法在不污染用户改动的前提下分离。
  - 因此本轮只交付报告与验证结果，改动保留在工作区，由用户决定如何分批入库。未执行 `git reset --hard`、`git clean -fd`、`git add .`，未改写历史，未推送，未改远程地址。

## 7. 遗留问题

1. **提交决策**：Server 的 287 个替换文件如何入库需用户决策（建议：先提交用户 WIP，再单独提交 `refactor: unify Go module path to aim/aim-server`）。
2. **集成/E2E 未执行**：Docker daemon 当前无响应，需恢复容器（api 10001/10002、livekit 7880、kafka、postgres、redis、rustfs）后跑 `test/integration`、`test/e2e` 与登录/IM 收发/历史与离线/RTC 信令/LiveKit Token 回归。
3. **`-race` 无法执行**：需具备 CGO 的 Linux 环境。
4. **明文密钥**：`config/aim-rtc.yml` 的 `livekitAPISecret`、`config/object-storage.yml` 的 `secretAccessKey: aim12345`、`config/aim-push.yml` 的 `masterSecret` 均已入库。迁移到环境变量会改变部署语义，需用户决策。
5. **镜像同步 workflow**：`.github/sync-release.yml` 指向个人仓库 `liaozhimingandy/aim-docker`，属既有配置，未改；如需改为组织仓库需用户确认。
6. **`artifacts/` 旧产物**：内含旧模块路径字符串，建议确认后删除。
