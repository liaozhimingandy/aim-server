---
title: 'OpenIM Configuration Files and Common Configuration Item Modifications Guide'

## Configuration Files Explanation

| Configuration File              | Description                                                  |
| ------------------------------- | ------------------------------------------------------------ |
| **kafka.yml**                   | Configurations for Kafka username, password, address, etc.   |
| **redis.yml**                   | Configurations for Redis password, address, etc.             |
| **minio.yml**                   | Configurations for MinIO username, password, address, and external IP/domain; failing to modify external IP or domain may cause image file sending failures |
| **zookeeper.yml**               | Configurations for ZooKeeper user, password, address, etc.   |
| **mongodb.yml**                 | Configurations for MongoDB username, password, address, etc. |
| **log.yml**                     | Configurations for log level and storage directory.          |
| **notification.yml**            | Configurations for events like adding friends, creating groups, etc. |
| **share.yml**                   | Common configurations needed by various OpenIM services, such as secret. |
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
| **aim-rpc-msg.yml**          | Configurations for listening IP, port, and whether to verify friendship before sending messages in aim-rpc-msg service. |

## Common Configuration Item Modifications

| Configuration Item Modification                       | Configuration File      |
| ----------------------------------------------------- | ----------------------- |
| Using MinIO for image and video file object storage   | `minio.yml`             |
| Adjusting production environment logs                 | `log.yml`               |
| Verifying friendship before sending messages          | `aim-rpc-msg.yml`    |
| Modifying secret                                      | `share.yml`             |
| Using OSS, COS, AWS, Kodo for image and video storage | `aim-rpc-third.yml`  |
| Setting multiple login policy                         | `aim-msggateway.yml` |
| Setting up offline push                               | `aim-push.yml`       |

## Starting Multiple Instances of an OpenIM Service

To start multiple instances of an OpenIM service, simply increase the corresponding port numbers and modify the `start-config.yml` file in the project root directory. Restart the service to take effect. For example, the configuration to start 2 instances of `aim-rpc-user` is as follows:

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
