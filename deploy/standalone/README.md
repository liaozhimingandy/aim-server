# AIM Server 单服务部署

这个目录只启动 **AIM Server 一个容器**。PostgreSQL、Redis、Kafka、RustFS 都假定已经在外部独立部署，地址和凭证通过同目录的 `.env` 注入。

AIM Server 是一个容器内拉起全部 AIM 进程（API、WebSocket Gateway、各 RPC、消息转储、push、定时任务），不是每个 RPC 一个容器。

## 目录

```text
deploy/standalone/
├── docker-compose.yml   # 只有 aim-server 一个 service
├── .env.example         # 所有外部依赖地址/凭证
├── entrypoint.sh        # 源码；构建镜像时已复制到 /opt/aim/entrypoint.sh
└── README.md
```

`entrypoint.sh` 已经封装进镜像，并且是镜像的默认 `ENTRYPOINT`（`/opt/aim/entrypoint.sh`）。所以无论 `docker run` 还是 Compose，都不需要挂载脚本或配置文件；仓库里保留该脚本是为了审查和后续修改，改了脚本必须重新构建镜像才会生效。

## 启动

### 直接用镜像（一条命令）

```bash
cp .env.example .env
# 编辑 .env：至少改掉 POSTGRES_*、REDIS_*、KAFKA_ADDRESS、S3_*、RTC_*、SHARE_SECRET

docker run -d --name aim-server \
  --env-file .env \
  -p 10002:10002 \
  -p 10001:10001 \
  -v "$PWD/logs:/aim-server/logs" \
  registry.cn-hangzhou.aliyuncs.com/aim/aim-server:main
```

`--env-file .env`、两个端口映射、日志目录就是全部启动参数。镜像会自动把环境变量渲染成 YAML 再拉起所有进程。

看日志：

```bash
docker logs -f aim-server
```

### 用 Compose

```bash
cd deploy/standalone
cp .env.example .env
# 编辑 .env
docker compose up -d
docker compose logs -f aim-server
```

健康检查：

```bash
curl -sS http://127.0.0.1:10002/auth/get_admin_token \
  -H 'operationID: health' \
  -H 'Content-Type: application/json' \
  -d '{"secret":"<你的 SHARE_SECRET>","userID":"imAdmin"}'
```

返回 `errCode=0` 即 API 正常。

## 对外端口

| 端口 | 用途 |
|---|---|
| `10002` | HTTP API |
| `10001` | WebSocket Gateway |

其余 RPC 端口只在容器内部使用，不对外暴露。`10170` 是 push RPC，由同容器内的 msgtransfer 调用，也不需要映射到宿主机。

## 配置是怎么进容器的

容器启动时，镜像默认入口 `/opt/aim/entrypoint.sh` 会用环境变量重写 `/aim-server/config` 下的 8 个文件：

- `postgres.yml`
- `redis.yml`
- `kafka.yml`
- `object-storage.yml`
- `aim-rtc.yml`
- `aim-push.yml`
- `share.yml`
- `log.yml`

其余配置（`discovery.yml`、`aim-api.yml`、`aim-msggateway.yml`、各 RPC 配置等）继续使用镜像默认值。AIM 的 RPC 发现是静态模式，所有进程都在同一个容器里，所以 `discovery.yml` 里的 `127.0.0.1:102xx` 不需要改。

配置目录默认是 `/aim-server/config`，可以用 `AIM_CONFIG_DIR` 改成其他可写目录。容器内该目录必须可写；如果你把配置目录只读挂载进来，启动会直接报“配置目录不可写”。

改了 `.env` 后环境变量不会自动进入已创建的容器，需要重建容器：

```bash
# docker run 方式
docker rm -f aim-server && docker run -d ...   # 用原来的 docker run 命令

# Compose 方式
docker compose up -d --force-recreate
```

只校验配置渲染、不启动服务：

```bash
docker run --rm --env-file .env <image> \
  sh -c 'AIM_CONFIG_ONLY=1 /opt/aim/entrypoint.sh'
```

## 外部依赖的关键点

### PostgreSQL

- 建议使用 PostgreSQL 19.x；`migrateOnStart=true` 会在启动时自动建表/迁移。
- 远程库的 `POSTGRES_SSL_MODE` 按服务端要求设置，内网测试常用 `disable`。
- 连接串示例：`postgresql://aim:Aim2026@8.134.58.183:6432/aim` 对应：
  `POSTGRES_HOST=8.134.58.183`、`POSTGRES_PORT=6432`、`POSTGRES_USERNAME=aim`、`POSTGRES_PASSWORD=Aim2026`、`POSTGRES_DATABASE=aim`、`POSTGRES_SSL_MODE=disable`。

### Redis

- `REDIS_ADDRESS` 只写 `host:port`，不要写 `redis://`。
- 有密码就填 `REDIS_PASSWORD`；`REDIS_MODE` 支持 `standalone` / `sentinel` / `cluster`，当前按单节点配置。

### Kafka

最容易出错的是 advertised listener：

- AIM 容器连 `KAFKA_ADDRESS` 成功，broker 返回的元数据里还会带自己的 `advertised.listeners`。
- 如果 Kafka 通告的是 `localhost:9092`，AIM 容器会去连容器自己的 `localhost`，必然失败。
- 把 Kafka 的 `advertised.listeners` 改成容器可达的地址（同一 Docker 网络用 `kafka:9092`，跨主机用宿主机内网 IP），再让 `KAFKA_ADDRESS` 指向同一个地址。
- `KAFKA_TLS_ENABLE=true` 时按需填 CA/客户端证书路径；证书需要挂载进容器，当前模板没有挂载证书目录，启用 TLS 时请自行加 volume。

### RustFS / S3

- `S3_ENDPOINT` 是 AIM 服务端访问对象存储的地址，容器内必须可达。
- `S3_PUBLIC_ENDPOINT` 是客户端拿预签名 URL 后访问的地址，必须是浏览器/手机可达的公网地址。
- 两个地址的 Host 必须与签名时一致；如果公网走反向代理，代理不能改写 Host，否则预签名 URL 会 `SignatureDoesNotMatch`。
- bucket 不存在时 AIM 会自动创建；RustFS 侧需要保证 access key / secret key 有建桶和读写权限。
- 非 AWS 的 S3 兼容服务一般保持 `S3_FORCE_PATH_STYLE=true`。

### RTC / LiveKit

LiveKit 的连接地址和凭据随部署环境变化，镜像里的 `config/aim-rtc.yml` 不保存可用地址或密钥，由 `entrypoint.sh` 从 `RTC_*` 环境变量渲染。**`AIMENV_AIM_RTC_LIVEKITAPISECRET` 已废弃，统一改为 `RTC_LIVEKITAPISECRET`。**

| 环境变量 | 必填 | 说明 |
| --- | --- | --- |
| `RTC_ENABLE` | 否 | 是否开启通话，默认 `true`；设为 `false` 时下面四项都可留空 |
| `RTC_LIVEKITURL` | 开启通话时必填 | **客户端**连接的 LiveKit 信号地址，`wss://livekit.example.com` 或 `ws://<host>:7880`；必须是浏览器/手机可达地址 |
| `RTC_LIVEKITAPIURL` | 建议必填 | **服务端**调用 LiveKit RoomService 的 `http(s)` 地址，容器内必须可达，例如 `http://host.docker.internal:7880` 或 `http://livekit:7880`。留空时由 `RTC_LIVEKITURL` 推导，容器内可能不可达 |
| `RTC_LIVEKITAPIKEY` | 开启通话时必填 | LiveKit API Key（不是 Secret） |
| `RTC_LIVEKITAPISECRET` | 开启通话时必填 | LiveKit API Secret，只注入服务端，绝不能下发客户端 |

示例：

```dotenv
RTC_ENABLE=true
RTC_LIVEKITURL=wss://livekit.example.com
RTC_LIVEKITAPIURL=http://host.docker.internal:7880
RTC_LIVEKITAPIKEY=your-livekit-api-key
RTC_LIVEKITAPISECRET=your-livekit-api-secret
```

注意：

- `RTC_LIVEKITURL` 与 `RTC_LIVEKITAPIURL` 可以不同：前者给客户端连，后者给容器内服务端连。
- LiveKit 服务端 Webhook（`POST /rtc/webhook/livekit`）依赖 `RTC_LIVEKITAPIKEY` / `RTC_LIVEKITAPISECRET` 验签，请保证与 LiveKit 服务端配置的 key/secret 一致。
- 直接运行二进制同样读取 `RTC_*` 环境变量（`aim-rtc.yml` 对应环境变量前缀为 `RTC`），启动时若缺少必填项会直接报错并明确提示变量名。

### 离线推送

`aim-push.yml` 也由 `entrypoint.sh` 渲染，默认关闭，不影响 IM 在线消息链路：

| 环境变量 | 说明 |
| --- | --- |
| `PUSH_ENABLE` | `none`（默认关闭）/ `getui` / `jpush` |
| `PUSH_GETUI_APPKEY` / `PUSH_GETUI_MASTERSECRET` | 启用 `getui` 时必填 |
| `PUSH_JPUSH_APPKEY` / `PUSH_JPUSH_MASTERSECRET` | 启用 `jpush` 时必填 |
| `PUSH_JPUSH_PUSHURL` | 可选，自定义 JPush 推送地址 |

### 同机部署时怎么填地址

`docker-compose.yml` 已加入：

```yaml
extra_hosts:
  - "host.docker.internal:host-gateway"
```

依赖在宿主机上时用 `host.docker.internal:端口`；依赖在其他机器时直接填那台机器的 IP 或域名。

## 安全

- `SHARE_SECRET` 同时是 `/auth/get_admin_token` 的管理员密钥，必须换成足够长的随机值，不能沿用示例。
- `.env` 不要提交到 Git。
- `10002` 暴露到公网时，至少要放在反向代理/网关后面做 TLS 和访问控制；AIM 的 API 目前没有内置账号密码登录体系，管理员接口一旦泄露等于全量数据可操作。
- `S3_ACCESS_KEY` / `S3_SECRET_KEY` 只通过 `.env` 注入，不要写进 compose 或镜像。

## 升级与回滚

```bash
# 改 .env 里的 AIM_SERVER_IMAGE 为新的 sha- 标签
docker compose pull
docker compose up -d
```

生产环境建议固定 `sha-xxxxxxxx` 标签或 image digest，不要用 `main`/`latest`。回滚只需把 `AIM_SERVER_IMAGE` 改回上一个标签再 `up -d`。

## 常见故障

| 现象 | 排查 |
|---|---|
| 容器启动即退出 | `docker logs aim-server` 看是否缺少必填环境变量或配置渲染失败；报 `缺少环境变量 X` 就补 `.env`，其中通话相关检查 `RTC_LIVEKITURL` / `RTC_LIVEKITAPIKEY` / `RTC_LIVEKITAPISECRET` |
| 容器启动报 `aim-rtc.yml: livekitAPISecret is empty` | 确认 `.env` 已改为 `RTC_LIVEKITAPISECRET`（旧名称 `AIMENV_AIM_RTC_LIVEKITAPISECRET` 不再生效），并用 `docker compose up -d --force-recreate` 重建容器 |
| 通话发起报 `rtc disabled or livekit not configured` | 检查 `RTC_ENABLE=true` 以及 `RTC_LIVEKITURL` / `RTC_LIVEKITAPIKEY` 是否传入容器；必要时设置 `RTC_LIVEKITAPIURL` 为容器内可达地址 |
| 报“配置目录不可写” | 配置目录被只读挂载；去掉 `:ro` 或用 `AIM_CONFIG_DIR` 指向可写目录 |
| 想进容器手工排查 | `docker run --rm -it --env-file .env <image> /bin/sh`（传参数会跳过启动脚本，直接执行该命令） |
| API 起来了但消息发不出去 | Kafka advertised listener、`KAFKA_ADDRESS`、topic 自动创建 |
| 图片上传 403 / 签名错误 | `S3_PUBLIC_ENDPOINT` 与客户端实际访问地址不一致，或代理改了 Host |
| 数据库连接失败 | `POSTGRES_HOST/PORT/SSL_MODE`，以及远程库是否允许该来源 IP |
| Redis 连接失败 | `REDIS_ADDRESS` 是否误带 `redis://`，密码是否正确，DB 是否存在 |

## 对象保留策略与定时清理

保留天数属于部署期策略，全部由环境变量渲染进容器内的 `config/aim-crontask.yml`，改天数不需要重建镜像：

| 环境变量 | 默认 | 作用 |
|---|---|---|
| `AIM_CRON_EXECUTE_TIME` | `0 2 * * *` | 清理任务 cron 表达式（每天 02:00） |
| `AIM_CRON_FILE_EXPIRE_TIME` | `15` | 聊天媒体（图片/文件/语音/视频/视频封面）保留天数 |
| `AIM_CRON_SDKLOG_EXPIRE_TIME` | `28` | SDK 日志对象保留天数（与聊天媒体分开） |
| `AIM_CRON_RETAIN_CHAT_RECORDS` | `365` | 聊天记录保留天数（消息体，不是对象） |
| `AIM_CRON_DELETE_OBJECT_TYPES` | `["msg-picture","msg-file","msg-voice","msg-video","msg-video-snapshot"]` | 参与媒体清理的分组 |
| `AIM_CRON_SDKLOG_OBJECT_TYPES` | `["sdklog"]` | 参与日志清理的分组 |

要点：

- **表情包永不参与清理**：表情对象写在 `sticker/` 命名空间，元数据只落 `im_sticker_*`，不进 `im_object`，清理任务扫不到。
- **头像按分组永久保留**：头像走服务端代理上传 `POST /object/avatar_upload`，对象落在 `aim/avatar/<userID>/<日期>/`、`im_object.group_name = 'avatar'`。清理任务只处理 `deleteObjectType` 里列出的分组，`avatar` 不在其中，SQL 层还额外硬排除该分组，即使误配也删不掉。
- **老头像仍受保护**：历史头像如果是通用上传（分组为空），仍由 `im_user.face_url` / `im_group.face_url` 的反查兜底排除，不会被按天清理。
- **空分组一起清理**：`im_object.group_name` 为空的早期对象（老客户端没传 `cause`）随媒体轮次一起过期，否则永远清不掉。
- 对象到期后，历史消息里的媒体地址会 404，消息体本身仍保留到 `AIM_CRON_RETAIN_CHAT_RECORDS`。撤回/删除消息不会提前释放对象。
- 同一物理对象按内容 md5 去重，引用计数归零才真正删除 S3 对象。

## 对象存储约束：桶与入口域名解绑

一句话：**桶只跟项目，不跟域名。** 全项目固定一个桶 `aim`，只走 path-style；域名只到 Nginx 为止。

- 服务端只用 `S3_BUCKET=aim` + `S3_FORCE_PATH_STYLE=true` 访问内部 endpoint，客户端永远拿不到内部地址。
- `AIM_OBJECT_URL_PREFIX=https://api.aim.alsoapp.com/object/` 只决定"消息里写的对外访问前缀"，与桶名无关。
- RustFS 侧**严禁**设置 `RUSTFS_SERVER_DOMAINS`：该变量开启 virtual-hosted-style，会把请求 Host 里的子域当成桶名来源（`file.aim.alsoapp.com` 就会变成一个桶）。
- Nginx `file.*` 域只放行 `GET/HEAD/OPTIONS`，写操作一律 `405`，根路径 `404`：入口域名永远不可能建桶、改对象、删对象。
- 服务端启动期校验桶名：含 `.` `/` `:` 或非小写直接启动失败，避免有人把域名/URL 写进 `S3_BUCKET`。

巡检（只读，发现非 `aim` 桶会退出码 1）：

```bash
sh deploy/standalone/scripts/check_object_storage.sh
```
