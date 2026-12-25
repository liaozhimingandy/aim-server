# 官方表情包素材（种子目录，不参与运行）

这里的 PNG / GIF / WebP 是官方表情包的**源素材**，用途只有一个：
`tools/sticker-ops` 重新上传或校验对象存储里的表情包时读取它们。

## 运行期不依赖这些文件

- 服务端二进制只内嵌 `pkg/stickerlibrary/assets/manifest.json`（目录元数据：包名、尺寸、sha256、相对文件名），
  **不再内嵌任何图片**；镜像里也没有这些图片。
- 表情包二进制唯一来源是对象存储（RustFS/S3），表 `im_sticker_sticker` 的
  `object_key` / `thumbnail_object_key` 指向它，API 只返回签名直链。
- 历史相对路径链接 `/sticker/file/<pack>/<file>` 现在只做 302 跳转到对象存储，
  对象缺失返回 410，不会再回退到本地文件。

## 重新上传

```bash
go run ./tools/sticker-ops migrate --ensure-catalog --verify
# 默认读 ./tools/sticker-ops/assets，可用 -assets 指定其它目录
```

素材由 `generate_assets.py` 程序化生成（AIM Sticker Studio，CC BY 4.0）。