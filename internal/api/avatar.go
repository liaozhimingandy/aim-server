package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"path"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"

	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/s3/s3std"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// 头像对象独立成一个分组（im_object.group_name = 'avatar'）。
//
// 为什么单独开一条上传链路，而不是复用通用上传接口：
// 通用上传（/object/initiate_form_data、SDK 的 im.uploadFile）分组由客户端 cause 决定，
// 客户端不传 cause 时 group 是空串，落库后就跟「聊天图片/视频」这类 15 天清理对象混在一起，
// 只能靠 face_url 反查兜底保护（见 pg 包的 expiredAvatarGuard）。
// 头像改成自己的分组后，清理侧天然不会命中它，保护逻辑从「反查引用」变成「按分组」。
const (
	// AvatarObjectGroup 是头像的对象分组名，清理任务永远不处理这个分组。
	AvatarObjectGroup = "avatar"
	// avatarKeyPrefix 是头像在共享桶里的 key 前缀（与聊天媒体的 aim/direct 分开，便于运维定位）。
	avatarKeyPrefix = "aim/avatar"
	// avatarMaxBytes 是头像二进制上限。客户端裁剪到 640px 方形 JPEG 后通常 30~120KB，
	// 2MB 足够覆盖高 DPI 屏与 PNG/WebP，同时挡住拿这个接口当网盘用的情况。
	avatarMaxBytes = 2 << 20
	// avatarObjectEngine 与 S3 驱动名一致（AIM 只支持标准 S3，配置里 enable: s3）。
	avatarObjectEngine = "s3"
	// avatarCacheControl 头像内容不常变，允许客户端/代理缓存一天。
	avatarCacheControl = "public, max-age=86400"
)

// AvatarApi 负责头像这一条「服务端代理上传」的链路。
//
// 为什么不走预签名：头像体积小（≤2MB），前端只想要「一次请求拿到可长期使用的 URL」，
// 服务端代理上传省掉了客户端拼 multipart 直传 S3 的逻辑；对象 key 也由服务端生成，
// 客户端无法把 key 指到别的用户目录下。
type AvatarApi struct {
	objects *s3std.Client
	db      *pg.DB
}

// avatarUploadReq 是头像上传的请求体：图片按 base64 传输，避免客户端各自实现 multipart。
type avatarUploadReq struct {
	ContentType string `json:"contentType"`
	Data        string `json:"data"`
}

// NewAvatarApi 构造头像上传接口。依赖不可用时只降级（接口返回内部错误），不阻塞 IM 启动。
func NewAvatarApi(ctx context.Context, cfg *Config) *AvatarApi {
	api := &AvatarApi{}
	if cfg == nil {
		return api
	}
	if strings.TrimSpace(cfg.ObjectStorage.Bucket) != "" {
		client, err := s3std.New(ctx, nil, s3std.Config{
			Endpoint:        cfg.ObjectStorage.Endpoint,
			SignEndpoint:    cfg.ObjectStorage.PublicEndpoint,
			Region:          cfg.ObjectStorage.Region,
			Bucket:          cfg.ObjectStorage.Bucket,
			AccessKeyID:     cfg.ObjectStorage.AccessKeyID,
			SecretAccessKey: cfg.ObjectStorage.SecretAccessKey,
			SessionToken:    cfg.ObjectStorage.SessionToken,
			ForcePathStyle:  cfg.ObjectStorage.ForcePathStyle,
			PublicRead:      cfg.ObjectStorage.PublicRead,
		})
		if err != nil {
			log.ZWarn(ctx, "avatar object storage unavailable, avatar upload disabled", err)
		} else {
			api.objects = client
		}
	} else {
		log.ZWarn(ctx, "avatar object storage not configured (bucket empty), avatar upload disabled", nil)
	}
	if db, err := pg.OpenShared(ctx, cfg.Postgres); err != nil {
		log.ZWarn(ctx, "avatar object metadata store unavailable, avatar upload disabled", err)
	} else {
		api.db = db
	}
	return api
}

// Upload 处理 POST /object/avatar_upload：{contentType, data(base64)} → {url, name, size, contentType}。
//
// 返回的 url 与通用上传一致（objectURLPrefix + im_object.name），客户端拿它直接写
// im_user.face_url / im_group.face_url，/object/<name> 由 ObjectRedirect 换预签名地址。
func (a *AvatarApi) Upload(c *gin.Context) {
	ctx := c.Request.Context()
	if a == nil || a.objects == nil || a.db == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("avatar storage unavailable"))
		return
	}
	userID := strings.TrimSpace(mcontext.GetOpUserID(c))
	if userID == "" {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("avatar upload requires login"))
		return
	}
	var req avatarUploadReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	raw := strings.TrimSpace(req.Data)
	if i := strings.Index(raw, "base64,"); i >= 0 {
		raw = raw[i+len("base64,"):]
	}
	if raw == "" {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("data is empty"))
		return
	}
	// base64 膨胀约 4/3，先按字符串长度粗筛，避免为大包分配内存。
	if len(raw) > avatarMaxBytes/3*4+8 {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("avatar is too large, limit 2MB"))
		return
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("data is not valid base64"))
		return
	}
	if len(data) == 0 {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("avatar is empty"))
		return
	}
	if len(data) > avatarMaxBytes {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("avatar is too large, limit 2MB"))
		return
	}
	// 以文件头判定真实类型，不信任客户端传的 contentType。
	ext, contentType, ok := avatarImageType(data)
	if !ok {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("unsupported image type, expect jpeg/png/webp"))
		return
	}

	uid, err := uuid.NewRandom()
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("generate object key failed"))
		return
	}
	// key 由服务端生成：aim/avatar/<userID>/<YYYYMMDD>/<hex>.ext，客户端无法指定路径。
	key := path.Join(avatarKeyPrefix, userID, time.Now().Format("20060102"), hex.EncodeToString(uid[:])+ext)
	if err := a.objects.PutObject(ctx, key, data, contentType, avatarCacheControl); err != nil {
		log.ZError(ctx, "avatar put object failed", err, "key", key, "size", len(data))
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("avatar storage write failed"))
		return
	}

	sum := sha256.Sum256(data)
	// name 是外部可见的对象名（/object/<name>），必须 URL 安全且唯一，用随机串而不是用户输入。
	name := "avatar_" + hex.EncodeToString(uid[:10]) + ext
	obj := &model.Object{
		Name:        name,
		UserID:      userID,
		Hash:        "avatar_" + hex.EncodeToString(sum[:8]),
		Engine:      avatarObjectEngine,
		Key:         key,
		Size:        int64(len(data)),
		ContentType: contentType,
		Group:       AvatarObjectGroup,
		CreateTime:  time.Now(),
	}
	if err := pg.NewObject(a.db).SetObject(ctx, obj); err != nil {
		log.ZError(ctx, "avatar set object metadata failed", err, "name", name, "key", key)
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("avatar metadata write failed"))
		return
	}

	var prefix string
	if err := setURLPrefix(c, &prefix); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("resolve object url prefix failed"))
		return
	}
	log.ZInfo(ctx, "avatar uploaded", "name", name, "key", key, "size", len(data), "group", AvatarObjectGroup)
	apiresp.GinSuccess(c, gin.H{
		"url":         prefix + name,
		"name":        name,
		"size":        len(data),
		"contentType": contentType,
	})
}

// avatarImageType 用文件头判定图片类型：JPEG / PNG / WebP。
func avatarImageType(b []byte) (ext, contentType string, ok bool) {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return ".jpg", "image/jpeg", true
	case len(b) >= 8 && bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return ".png", "image/png", true
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return ".webp", "image/webp", true
	}
	return "", "", false
}
