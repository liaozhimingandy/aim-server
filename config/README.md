---
title: 'AIM Configuration Files and Common Configuration Item Modifications Guide'

> Configuration precedence is unified as: **program defaults < config files < ENV variables**. An empty/whitespace ENV value is treated as unset and keeps the config file value. See `docs/CONFIGURATION.md` and `deploy/standalone/README.md` for full deployment and Docker Compose instructions (this `config/` directory is packaged into the image at `/aim-server/config` during build; Compose no longer mounts config files and only passes required/optional ENV overrides). Full environment variable reference: `D:\temp\im\docs-aim\docs\deployment\environment-variables.md`.
>
> Production secrets (`share.yml#secret`, `postgres.yml#password`, `object-storage.yml#secretAccessKey`, LiveKit secrets) must be injected through ENV/Secrets and never committed to the repository or image.

## Configuration Files Explanation

| Configuration File              | Description                                                  |
| ------------------------------- | ------------------------------------------------------------ |
| **kafka.yml**                   | Configurations for Kafka username, password, address, etc.   |
| **redis.yml**                   | Configurations for Redis password, address, etc.             |
| **object-storage.yml**                   | Standard S3 object storage connection: provider, internal/public endpoint, region, bucket and credentials; a wrong public endpoint may cause image and file sending failures |
| **zookeeper.yml**               | Configurations for ZooKeeper user, password, address, etc.   |
| **mongodb.yml**                 | Configurations for MongoDB username, password, address, etc. |
| **log.yml**                     | Configurations for log level and storage directory.          |
| **notification.yml**            | Configurations for events like adding friends, creating groups, etc. |
| **share.yml**                   | Common configurations needed by various AIM services, such as secret. |
| **webhooks.yml**                | Configurations for URLs in Webhook.                          |
| **local-cache.yml**             | Local cache configurations.                                  |
| **aim-rpc-third.yml**        | Configurations for listening IP, port, and storage settings for images and videos in aim-rpc-third service. |
| **aim-rpc-user.yml**         | Configurations for listening IP and port in aim-rpc-user service. |
| **aim-api.yml**              | Configurations for listening IP, port, etc., in aim-api service. |
| **aim-crontask.yml**         | Configurations for aim-crontask service.                  |
| **aim-msggateway.yml**       | Configurations for listening IP, port, etc., in aim-msggateway service. |
| **aim-msgtransfer.yml**      | Configurations for aim-msgtransfer service.               |
| **aim-push.yml**             | Configurations for listening IP, port, and offline push settings in aim-push service. |
| **aim-rpc-auth.yml**         | Configurations for listening IP, port, and token expiration settings in aim-rpc-auth service. |
| **aim-rpc-conversation.yml** | Configurations for listening IP, port, etc., in aim-rpc-conversation service. |
| **aim-rpc-friend.yml**       | Configurations for listening IP, port, etc., in aim-rpc-friend service. |
| **aim-rpc-group.yml**        | Configurations for listening IP, port, etc., in aim-rpc-group service. |
| **aim-rpc-qr.yml**           | Configurations for listening IP, port, etc., in aim-rpc-qr service. |
| **aim-rpc-msg.yml**          | Configurations for listening IP, port, and whether to verify friendship before sending messages in aim-rpc-msg service. |

## Common Configuration Item Modifications

| Configuration Item Modification                       | Configuration File      |
| ----------------------------------------------------- | ----------------------- |
| Using standard S3 object storage (currently RustFS) for images and files   | `object-storage.yml`             |
| Adjusting production environment logs                 | `log.yml`               |
| Verifying friendship before sending messages          | `aim-rpc-msg.yml`    |
| Modifying secret                                      | `share.yml`             |
| Using OSS, COS, AWS, Kodo for image and video storage | `aim-rpc-third.yml`  |
| Setting multiple login policy                         | `aim-msggateway.yml` |
| Setting up offline push                               | `aim-push.yml`       |

## Starting Multiple Instances of an AIM Service

To start multiple instances of an AIM service, simply increase the corresponding port numbers and modify the `start-config.yml` file in the project root directory. Restart the service to take effect. For example, the configuration to start 2 instances of `aim-rpc-user` is as follows:

```yaml
rpc:
  registerIP: ''
  listenIP: 0.0.0.0
  ports: [ 10110, 10111 ]

prometheus:
  enable: true
  ports: [ 20100, 20101 ]
```

Modify `start-config.yml`:

```yaml
serviceBinaries:
  aim-rpc-user: 2
```
