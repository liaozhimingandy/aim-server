# AIM Object Storage（RustFS / 标准 S3）

## 1. 目标架构

```text
AIM RPC / Business
        |
        v
AIM ObjectStorage Interface  (third_party/aim-tools/s3.Interface)
        |
        v
AIM Standard S3 Adapter      (third_party/aim-tools/s3/s3std)
        |
        v
RustFS  (当前唯一部署对象存储)
```

约束：

- 业务层只依赖 `s3.Interface`，不直接调用 AWS SDK，也不感知 RustFS。
- `s3std` 只使用标准 S3 API，不包含任何厂商专有 API。
- 未来更换 Ceph RGW、AWS S3 或其他 S3 兼容服务，只修改 `object-storage.yml` 的 endpoint/region/bucket/凭证。
- 不再保留 MinIO 驱动、MinIO SDK、MinIO 配置和 MinIO 部署入口。

## 2. 代码结构

| 位置 | 作用 |
| --- | --- |
| `third_party/aim-tools/s3/s3.go` | AIM 对象存储接口、图片缓存接口与公共类型 |
| `third_party/aim-tools/s3/s3std/std.go` | 标准 S3 适配器：对象 CRUD、分片、预签名、FormData |
| `third_party/aim-tools/s3/s3std/thumbnail.go` | 图片缩略图生成与缓存 |
| `third_party/aim-tools/s3/s3std/image.go` | 图片解码、缩放、尺寸计算 |
| `pkg/common/storage/controller/s3.go` | 业务侧 S3Database 封装 |
| `internal/rpc/third/third.go` | 只创建 `s3std` 适配器，不再按厂商分支 |
| `test/integration/object_storage_test.go` | 面向 AIM 接口的真实对象存储集成测试 |

## 3. 接口能力

`s3.Interface` 覆盖：

- `PresignedPutObject`
- `AccessURL`（GET 预签名、下载文件名/Content-Type、图片缩略图）
- `DeleteObject`
- `StatObject`
- `CopyObject`
- `InitiateMultipartUpload` / `AuthSign` / `ListUploadedParts` / `CompleteMultipartUpload` / `AbortMultipartUpload`
- `FormData`（预签名 POST）

统一错误、统一超时、统一 Content-Type/Metadata、统一资源释放；分片大小与并发由客户端按 `PartSize`/`PartLimit` 执行。

## 4. 配置

配置文件：`config/object-storage.yml`

```yaml
provider: s3
endpoint: http://localhost:10005          # 服务端访问
publicEndpoint: http://localhost:10005    # 客户端访问预签名 URL
region: us-east-1
bucket: aim
accessKeyID: root
secretAccessKey: aim12345
forcePathStyle: true
publicRead: false
```

环境变量覆盖前缀为 `AIMENV_OBJECT_STORAGE_`，例如：

```bash
AIMENV_OBJECT_STORAGE_ENDPOINT=http://rustfs:9000
AIMENV_OBJECT_STORAGE_PUBLICENDPOINT=https://s3.example.com
AIMENV_OBJECT_STORAGE_REGION=us-east-1
AIMENV_OBJECT_STORAGE_BUCKET=aim
AIMENV_OBJECT_STORAGE_ACCESSKEYID=...
AIMENV_OBJECT_STORAGE_SECRETACCESSKEY=...
AIMENV_OBJECT_STORAGE_FORCEPATHSTYLE=true
```

`endpoint` 给 AIM 服务端访问 RustFS；`publicEndpoint` 给客户端访问预签名 URL。两者可以是不同地址。密钥只从环境变量或 Secret 注入，不写日志。

## 5. RustFS 部署

### Docker Compose

`docker-compose.yml` 使用 `rustfs/rustfs:1.0.7`：

- S3 API `10005:9000`
- Console `19001:9001`
- 数据目录 `/data`
- 健康检查 `GET /health`
- 凭证 `RUSTFS_ACCESS_KEY` / `RUSTFS_SECRET_KEY`

### Kubernetes

- `deployments/deploy/rustfs-statefulset.yml`：StatefulSet + Service + PVC
- `deployments/deploy/rustfs-secret.yml`：`aim-rustfs-secret`
- `deployments/deploy/openim-config.yml` 内嵌 `object-storage.yml`
- `deployments/deploy/openim-rpc-third-deployment.yml` 通过 `AIMENV_OBJECT_STORAGE_*` 注入 Secret

## 6. 上传路径

- 小文件/头像：`/object/initiate_form_data` 返回预签名 POST 字段；客户端按 multipart/form-data 直传 RustFS；成功后 `/object/complete_form_data` 登记元数据。
- 预签名 PUT：客户端向 `initiate_put` 返回的 URL 直传，适合不支持 POST Policy 的客户端。
- 大文件：初始化分片 → 逐片获取预签名 URL → 上传 → 查询已上传分片 → 完成/中止；中断后可恢复。

## 7. 验证

`test/integration/object_storage_test.go` 使用真实 RustFS，覆盖：

- 预签名 PUT/GET、Stat、Delete
- 5MB 与 100MB 分片上传、ListParts、Complete、Abort
- FormData 表单直传
- 图片缩略图 `AccessURL`

CI：

- `.github/workflows/build.yml` 启动 `rustfs/rustfs:1.0.7` 做镜像 smoke
- `.github/workflows/ci.yml` 的 `object-storage-integration` 启动 RustFS 并执行 `TestObjectStorage`

## 8. 迁移清单

已删除：

- `third_party/aim-tools/s3/minio`
- `third_party/aim-tools/s3/aws`、`cos`、`oss`、`kodo` 旧驱动
- `github.com/minio/minio-go/v7` 及间接依赖
- `config/minio.yml`
- `deployments/deploy/minio-secret.yml`、`minio-statefulset.yml`
- CI 中的 MinIO 容器与 `minio-integration` job
- Compose 中的 MinIO 服务

替换为：

- `third_party/aim-tools/s3/s3std`
- `config/object-storage.yml`
- `deployments/deploy/rustfs-*`
- `object-storage-integration` CI job
