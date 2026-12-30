# 部署说明

本文档覆盖两种部署形态：原生进程（开发/验证常用）与 RPC 单容器（`deploy/aim-rpc-consolidation`）。二者共用同一份配置目录。

## 1. 依赖组件

| 组件 | 用途 | 隔离测试环境示例 |
| --- | --- | --- |
| PostgreSQL 19 | 消息、好友、群、会话主存储 | 容器 `aim-pg19`，`localhost:15432`，库 `aim`，用户 `aim` |
| Redis | 会话缓存、Seq 缓存、在线状态 | 容器 `yourim-p06-redis`，`localhost:16479` |
| Kafka | 消息投递（toRedis / toPG / toPush / toOfflinePush） | 容器 `yourim-p06-kafka`，`localhost:19194` |
| RustFS | 图片/文件对象存储（third-rpc） | 容器 `yourim-p06-rustfs`，API `localhost:10005`，Console `10006` |

> 以上为 AIM 隔离测试环境端口，仅用于本地验证，不对应生产。

## 2. 编译

```powershell
$env:GOFLAGS='-mod=mod'; $env:GOPROXY='off'; $env:GOSUMDB='off'
$env:GOMODCACHE='<离线模块缓存>'; $env:GOCACHE='<离线构建缓存>'

go build ./...                                   # 全量编译校验
go build -o bin/aim-api.exe         .\cmd\aim-api
go build -o bin/aim-msggateway.exe  .\cmd\aim-msggateway
go build -o bin/aim-msgtransfer.exe .\cmd\aim-msgtransfer
go build -o bin/aim-push.exe        .\cmd\aim-push
go build -o bin/aim-crontask.exe    .\cmd\aim-crontask
foreach ($s in 'auth','user','friend','group','conversation','msg','third','qr') {
  go build -o "bin/aim-rpc-$s.exe" ".\cmd\aim-rpc\aim-rpc-$s"
}
```

Linux 交叉编译（容器镜像用）：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
```

## 3. 原生进程启动顺序

1. PostgreSQL 19 / Redis / Kafka / RustFS 就绪（RustFS 需预先建 bucket `aim`）。
2. 八个 RPC：`aim-rpc-auth`、`user`、`friend`、`group`、`conversation`、`msg`、`third`、`qr`，端口见 `SERVICE_CATALOG.md`（`aim-rpc-qr` 默认 10340）。
3. `aim-push`（10170）。
4. `aim-msgtransfer`（无监听端口，消费 Kafka）。
5. `aim-api`（HTTP 10102）。
6. `aim-msggateway`（WS 10101，gRPC 10401）。

每个进程都必须通过 `-c <config 目录>` 指定配置，例如：

```powershell
.\bin\aim-api.exe -c D:\...\config
```

## 4. RPC 单容器部署

目录：`deploy/aim-rpc-consolidation/`（覆盖七个基础 RPC 的历史单容器方案；`aim-rpc-qr` 作为独立进程由 `start-config.yml` / 各自部署单元拉起，模块说明见 [`internal/rpc/qr/README.md`](../internal/rpc/qr/README.md)）。

| 文件 | 作用 |
| --- | --- |
| `Dockerfile` | 将七个 RPC 静态二进制打进同一镜像 |
| `entrypoint.sh` | 依次启动七进程、Supervisor 式统一管理、信号转发 |
| `healthcheck.sh` | 逐端口/进程探测，任一 RPC 不可用即 unhealthy |
| `docker-compose.yml` | 单容器编排，发布 10402–10408 |
| `build.ps1` / `rollback.ps1` | 构建与回滚脚本 |
| `README.md` | 使用说明与验证记录 |

关键约束：

- 容器内七进程共享同一个配置目录，但必须使用容器内地址（服务名）而非宿主地址。
- `discovery.yml` 的 `services` 需指向容器内可达地址；跨容器时使用服务名。
- 健康检查必须覆盖全部七个必要 RPC，任何一个失败即报告 unhealthy。

## 5. 配置与静态服务发现

配置加载优先级统一为：**程序默认值 < config 文件 < ENV 环境变量**。ENV 为空字符串按未设置处理，保留 config 文件值。Docker 单服务部署见 `deploy/standalone/`：镜像构建时把仓库根目录 `config/` 打包到 `/aim-server/config`，Compose 不再挂载配置文件，只声明必须填写的 ENV，其他覆盖项通过 `.env` 传入；入口脚本只校验并启动服务，不再渲染 YAML。详细说明见 `deploy/standalone/README.md`、`docs/CONFIGURATION.md` 第 0 节以及文档库环境变量清单 `D:\temp\im\docs-aim\docs\deployment\environment-variables.md`。

- 入口：`config/discovery.yml`，`enable: static` + `static.services` 映射。
- 各 RPC 客户端均通过该映射直连，不再访问 etcd。
- 修改端口或地址时必须同步更新：
  1. 各服务自身 `aim-*-rpc.yml` 的 `rpc.ports`
  2. `discovery.yml` 的 `static.services`
  3. `docker-compose.yml` 的端口发布（单容器方案）
  4. 客户端/网关使用的连接地址

## 6. 停机与回滚

- 原生方式：按启动逆序终止，先 gateway/api，再 msgtransfer/push，最后 RPC。
- 容器方式：`docker compose stop`（entrypoint 会向所有子进程发送 SIGTERM 并等待优雅退出）；回滚使用 `rollback.ps1` 恢复独立 RPC 容器编排。
- 保留独立 RPC 启动方式，作为单容器方案的备用路径。

