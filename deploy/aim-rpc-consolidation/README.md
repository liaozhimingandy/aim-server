# AIM RPC 服务容器整合

把 7 个 RPC（auth / user / friend / group / conversation / msg / third）合并到 **1 个容器** `aim-rpc-all` 中运行。
不改 RPC 业务代码、不改 gRPC 接口、不改端口、不改消息协议、不改服务发现机制。

## 1. 整合前 / 后

| 项 | 整合前 | 整合后 |
|---|---|---|
| RPC 进程 | 7 个独立进程（按上游形态对应 7 个容器） | 1 个容器内 7 个进程 |
| RPC 端口 | 10402–10408 | 10402–10408（不变） |
| 静态服务发现 | `discovery.yml` 指向 `127.0.0.1:1040x` | 不变（宿主侧配置零改动） |
| 非 RPC 服务 | api / msggateway / msgtransfer / push / crontask 独立 | 不变 |

## 2. 目录结构

```
deploy/aim-rpc-consolidation/
├── Dockerfile            # 整合镜像（alpine + 7 个静态二进制 + 配置 + 进程管理器）
├── entrypoint.sh         # 统一进程管理：启动、就绪校验、监督、优雅停止
├── healthcheck.sh        # 健康检查：7 个进程存活 + 7 个端口可连
├── docker-compose.yml    # 单容器编排（10402-10408 发布到宿主）
├── build.ps1             # 交叉编译 + 组装构建上下文 + 构建镜像（离线）
├── rollback.ps1          # 快速回滚：停容器、回到原生进程启动方式
├── relay/                # 容器内 Kafka 回环中继（很小的 TCP 转发）
└── minio/Dockerfile      # 本地 MinIO 镜像（供 rpc-third 使用）
```

## 3. 为什么这样拆网络

- **Kafka 必须能通**：Kafka 容器的 `KAFKA_ADVERTISED_LISTENERS` 固定为 `PLAINTEXT://127.0.0.1:19194`。容器内 `127.0.0.1` 与宿主机不同，任何 bridge 网络容器拿到的 broker 地址都是不可用的 `127.0.0.1:19194`。因此容器内内置 `relay`，把容器内 `127.0.0.1:19194` 转发到 docker 网关 `172.18.0.1:19194`。Kafka 部署本身没有改动。
- **Mongo / Redis**：容器内配置改为走 `172.18.0.1` 的发布端口（37117 / 16479）。
- **MinIO**：Windows 原生 MinIO 进程对容器不可见，因此把 MinIO 也用本地镜像容器化（`yourim-p06-minio`，接入 `yourim-p06_default` 网络），rpc-third 通过服务名 `yourim-p06-minio:10005` 访问，宿主仍可用 `127.0.0.1:10005`。
- **宿主访问**：`10402-10408` 由 compose 发布到 Windows 宿主，现有 `127.0.0.1:1040x` 服务发现配置无需改动。

以上地址差异只在**容器内生效**（由 `build.ps1` 在构建上下文里做归一化替换），宿主侧配置文件保持原样。

## 4. 构建与启停

```powershell
cd D:\temp\im\workspace\open-im-server\deploy\aim-rpc-consolidation
.\build.ps1                 # 交叉编译 7 个 RPC + relay，构建 aim/aim-rpc-all:0.7-c
docker compose up -d        # 启动整合容器
docker ps --filter name=aim-rpc-all          # 看状态与 healthy
docker logs aim-rpc-all --tail 50            # 看 supervisor 事件
docker exec aim-rpc-all /usr/local/bin/healthcheck.sh   # 手工跑健康检查
docker compose stop / start / restart        # 优雅停止 / 恢复
```

## 5. 进程管理与健康检查

- **启动**：并行拉起 7 个进程，各自日志 `logs/<svc>.log`（同时落宿主 `./logs` 目录）。
- **就绪校验**：逐个等待端口可连（默认 60s 超时），任一失败立即全量终止并以非 0 退出。
- **运行期监督**：每 3s 检查 7 个进程与 Kafka 中继，任一退出 → 打印 CRITICAL + 该服务日志尾部 → 终止其余进程 → 退出 1，容器由 `restart: unless-stopped` 拉起。
- **健康检查**：`healthcheck.sh` 同时校验"进程存活 + 端口可连"，7/7 才 healthy。进程假活（活着但端口不通）也会被标 unhealthy。
- **优雅停止**：trap TERM/INT → 向全部子进程发 TERM，最多等 25s，超时 KILL。

## 6. 回滚

```powershell
.\rollback.ps1     # 停并删除整合容器，按原生方式重启 7 个 RPC 进程（复用 p06-runtime 配置与二进制）
```

原生启动脚本 `D:\temp\im\workspace\p06-runtime\start-server.ps1` 保持原样，未修改，随时可整体回退。
