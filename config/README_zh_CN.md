# 						AIM配置文件说明以及常用配置修改说明

> 配置优先级统一为：**程序默认值 < config 文件 < ENV 环境变量**。ENV 为空字符串或纯空白时视为未设置，保留 config 文件值。完整部署说明见 `docs/CONFIGURATION.md`；Docker Compose 部署见 `deploy/standalone/README.md`（镜像构建时把本目录 `config/` 打包进 `/aim-server/config`，Compose 不再挂载配置文件，仅通过必填/可选 ENV 覆盖）。完整环境变量清单见文档库 `D:\temp\im\docs-aim\docs\deployment\environment-variables.md`。
>
> 生产环境中的 `share.yml#secret`、`postgres.yml#password`、`object-storage.yml#secretAccessKey`、`aim-rtc.yml` 的 LiveKit 密钥必须通过 ENV / Secret 注入，禁止写死在仓库或镜像。

## 配置文件说明

| Configuration File              | Description                                                  |
| ------------------------------- | ------------------------------------------------------------ |
| **kafka.yml**                   | Kafka用户名、密码、地址等配置                                |
| **redis.yml**                   | Redis密码、地址等配置                                        |
| **object-storage.yml**                   | 标准 S3 对象存储连接配置：provider、内网/公网 endpoint、region、bucket 与凭证；公网 endpoint 配置错误可能导致图片文件发送失败 |
| **zookeeper.yml**               | ZooKeeper用户、密码、地址等配置                              |
| **mongodb.yml**                 | MongoDB用户名、密码、地址等配置                              |
| **log.yml**                     | 日志级别及存储目录等配置                                     |
| **notification.yml**            | 添加好友、创建群组等事件通知配置                             |
| **share.yml**                   | AIM各服务所需的公共配置，如secret等                       |
| **webhooks.yml**                | Webhook中URL等配置                                           |
| **local-cache.yml**             | 本地缓存配置                                                 |
| **aim-rpc-third.yml**        | aim-rpc-third服务的监听IP、端口及图片视频对象存储配置     |
| **aim-rpc-user.yml**         | aim-rpc-user服务的监听IP、端口配置                        |
| **aim-api.yml**              | aim-api服务的监听IP、端口等配置项                         |
| **aim-crontask.yml**         | aim-crontask服务配置                                      |
| **aim-msggateway.yml**       | aim-msggateway服务的监听IP、端口等配置                    |
| **aim-msgtransfer.yml**      | aim-msgtransfer服务配置                                   |
| **aim-push.yml**             | aim-push服务的监听IP、端口及离线推送配置                  |
| **aim-rpc-auth.yml**         | aim-rpc-auth服务的监听IP、端口及token有效期等配置         |
| **aim-rpc-conversation.yml** | aim-rpc-conversation服务的监听IP、端口等配置              |
| **aim-rpc-friend.yml**       | aim-rpc-friend服务的监听IP、端口等配置                    |
| **aim-rpc-group.yml**        | aim-rpc-group服务的监听IP、端口等配置                     |
| **aim-rpc-qr.yml**           | aim-rpc-qr服务的监听IP、端口等配置                        |
| **aim-rpc-msg.yml**          | aim-rpc-msg服务的监听IP、端口及消息发送是否验证好友关系等配置 |
| **aim-rtc.yml**              | 通话 RTC / LiveKit 配置；连接地址与密钥通过 `RTC_*` 环境变量注入，禁止写死 |

## 常用配置修改

| 修改配置项                                      | 配置文件                |
| ----------------------------------------------- | ----------------------- |
| 使用标准 S3 对象存储（当前为 RustFS）保存图片和文件               | `object-storage.yml`             |
| 生产环境日志调整                                | `log.yml`               |
| 发送消息是否验证好友关系                        | `aim-rpc-msg.yml`    |
| 修改secret                                      | `share.yml`             |
| 使用oss, cos, aws, kodo作为图片视频文件对象存储 | `aim-rpc-third.yml`  |
| 设置多端互踢策略                                | `aim-msggateway.yml` |
| 设置离线推送                                    | `aim-push.yml`       |
| 配置通话 LiveKit 地址与密钥                     | `aim-rtc.yml` + `RTC_*` 环境变量（`RTC_LIVEKITURL` / `RTC_LIVEKITAPIURL` / `RTC_LIVEKITAPIKEY` / `RTC_LIVEKITAPISECRET`） |

## 启动某个AIM服务的多个实例

若要启动某个AIM的多个实例，只需增加对应的端口数，并修改项目根目录下的`start-config.yml`文件，重启服务即可生效。例如，启动2个`aim-rpc-user`实例的配置如下：

```yaml
rpc:
  registerIP: ''
  listenIP: 0.0.0.0
  ports: [ 10110, 10111 ]

prometheus:
  enable: true
  ports: [ 20100, 20101 ]
```

修改`start-config.yml`:

```yaml
serviceBinaries:
  aim-rpc-user: 2
```



