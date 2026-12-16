# Building AIM Server

AIM Server 的 canonical 容器构建入口是仓库根目录的 `Dockerfile`，二进制构建入口是 `scripts/ci/build-binaries.sh`。

## 本地产出二进制

```bash
bash scripts/ci/build-binaries.sh "_output/bin/platforms/linux/amd64" linux amd64
```

产物：

```text
_output/bin/platforms/linux/amd64/aim-api
_output/bin/platforms/linux/amd64/aim-msggateway
_output/bin/platforms/linux/amd64/aim-msgtransfer
_output/bin/platforms/linux/amd64/aim-push
_output/bin/platforms/linux/amd64/aim-rpc-*
_output/bin/tools/linux/amd64/check-component
```

## 本地构建镜像

```bash
docker build -t aim-server:local .
```

镜像运行目录为 `/aim-server`，入口为：

```text
/aim-server/_output/bin/aim-mage
```

## CI

- `.github/workflows/build.yml`：多架构编译、smoke test、OCI 产物。
- `.github/workflows/publish-image.yml`：多架构镜像构建，按凭据动态推送 Docker Hub / 阿里云。

旧的单服务 Dockerfile 已删除；它们依赖已不存在的 `make` 目标和上游基础镜像，不再作为构建入口。
