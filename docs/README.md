# AIM Server 文档中心

本仓库文档以 AIM Server（PostgreSQL 19 单一存储）为主，`contrib/` 下仍保留上游 AIM 的贡献指南原文。

## AIM 交付文档（先读这四份）

| 文档 | 面向对象 | 内容 |
| --- | --- | --- |
| [DEPLOYMENT_GUIDE.md](DEPLOYMENT_GUIDE.md) | 部署/交付 | 组件与端口、构建参数、配置必改项、单机与容器部署、首次迁移、验收、升级回滚 |
| [OPERATIONS_GUIDE.md](OPERATIONS_GUIDE.md) | 运维/值班 | 巡检脚本、日志、进程管理、PG/Redis/Kafka/RustFS 运维、故障处置手册、一致性校验 |
| [API_REFERENCE.md](API_REFERENCE.md) | 客户端/服务端开发 | HTTP 全部路由、认证、错误码、消息内容类型、WS 指令与帧格式 |
| [INTEGRATION_GUIDE.md](INTEGRATION_GUIDE.md) | 接入方 | 接入时序、幂等与 Seq 语义、多端离线、媒体与群组流程、重试矩阵、自测清单 |

配套参考：[OBJECT_STORAGE.md](OBJECT_STORAGE.md)、[ARCHITECTURE.md](ARCHITECTURE.md)、[CONFIGURATION.md](CONFIGURATION.md)、[SERVICE_CATALOG.md](SERVICE_CATALOG.md)、[MESSAGE_FLOW.md](MESSAGE_FLOW.md)、[TESTING.md](TESTING.md)、[AIM_V1_COMPATIBILITY_MATRIX.md](AIM_V1_COMPATIBILITY_MATRIX.md)。

## 上游文档（AIM 原文）

## Table of Contents

1. [Contrib](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib) - Guidance on contributing and configurations for developers
2. [Conversions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib) - Coding conventions, logging policies, and other transformation tools


## Contrib

This section offers developers a detailed guide on how to contribute code, set up their environment, and follow the associated processes.

- [Code Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/code-conventions.md) - Rules and conventions for writing code in AIM.
- [Development Guide](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/development.md) - A guide on how to carry out development within AIM.
- [Git Cherry Pick](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/gitcherry-pick.md) - Guidelines on cherry-picking operations.
- [Git Workflow](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/git-workflow.md) - The git workflow in AIM.
- [Initialization Configurations](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/init-config.md) - Guidance on setting up and initializing AIM.
- [Docker Installation](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/install-docker.md) - How to install Docker on your machine.
- [Linux Development Environment](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/linux-development.md) - Guide to set up the development environment on Linux.
- [Local Actions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/local-actions.md) - Guidelines on how to carry out certain common actions locally.
- [Offline Deployment](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/offline-deployment.md) - Methods of deploying AIM offline.
- [Protoc Tools](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/protoc-tools.md) - Guide on using protoc tools.
- [Go Tools](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/util-go.md) - Tools and libraries in AIM for Go.
- [Makefile Tools](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/util-makefile.md) - Best practices and tools for Makefile.
- [Script Tools](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/util-scripts.md) - Best practices and tools for scripts.

## Conversions

This section introduces various conventions and policies within AIM, encompassing code, logs, versions, and more.

- [API Conversions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/api.md) - Guidelines and methods for API conversions.
- [Logging Policy](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/bash-log.md) - Logging policies and conventions in AIM.
- [CI/CD Actions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/cicd-actions.md) - Procedures and conventions for CI/CD.
- [Commit Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/commit.md) - Conventions for code commits in AIM.
- [Directory Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/directory.md) - Directory structure and conventions within AIM.
- [Error Codes](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/error-code.md) - List and descriptions of error codes.
- [Go Code Conversions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/go-code.md) - Conventions and conversions for Go code.
- [Docker Image Strategy](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/images.md) - Management strategies for AIM Docker images, spanning multiple architectures and image repositories.
- [Logging Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/logging.md) - Further detailed conventions on logging.
- [Version Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/version.md) - Naming and management strategies for AIM versions.


## For Developers, Contributors, and Community Maintainers

### Developers & Contributors

If you're a developer or someone keen on contributing:

- Familiarize yourself with our [Code Conventions](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/code-conventions.md) and [Git Workflow](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/git-workflow.md) to ensure smooth contributions.
- Dive into the [Development Guide](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/development.md) to get a hang of the development practices in AIM.

### Community Maintainers

As a community maintainer:

- Ensure that contributions align with the standards outlined in our documentation.
- Regularly review the [Logging Policy](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/bash-log.md) and [Error Codes](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/error-code.md) to stay updated.

## For Users

Users should pay particular attention to:

- [Docker Installation](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/install-docker.md) - Necessary if you're planning to use Docker images of AIM.
- [Docker Image Strategy](https://github.com/liaozhimingandy/aim-server/blob/main/docs/contrib/images.md) - To understand the different images available and how to choose the right one for your architecture.