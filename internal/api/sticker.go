package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/stickerlibrary"
	"aim/aim-server/pkg/stickerstore"

	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// StickerApi exposes the official catalog and per-user sticker state.
// Metadata and official artwork come from the embedded, license-audited manifest;
// user tables only store user_id-scoped installation/favorite/recent records.
type StickerApi struct {
	db     *pg.DB
	secret []byte
	// objects 是表情包二进制的唯一真实来源（RustFS）。为 nil 时退回「二进制内嵌 + API 直发」的
	// 旧路径，保证对象存储不可用时表情面板仍然可用（只是没有文件域名直链）。
	objects *stickerstore.Store

	// urlCache 缓存「assetID -> 已签好名的文件域名 URL」，避免表情面板一次打开就打上百次签名。
	urlMu    sync.Mutex
	urlCache map[string]stickerURLCacheEntry
}

type stickerURLCacheEntry struct {
	url         string
	expiresAtMs int64
}

const stickerURLTTL = 15 * time.Minute

type stickerAssetDTO struct {
	AssetID    string `json:"assetID"`
	PackID     string `json:"packID"`
	StickerID  string `json:"stickerID"`
	AltText    string `json:"altText"`
	Format     string `json:"format"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	FrameCount int    `json:"frameCount"`
	DurationMS int64  `json:"durationMs"`
	Animated   bool   `json:"animated"`
	Version    int    `json:"version"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Thumbnail  string `json:"thumbnail"`
	Source     string `json:"source"`
}

func NewStickerApi(ctx context.Context, cfg *Config) *StickerApi {
	api := &StickerApi{urlCache: make(map[string]stickerURLCacheEntry, 256)}
	if cfg != nil {
		api.secret = []byte("aim-sticker:" + cfg.Share.Secret)
		// 对象存储是表情包二进制的归属地：启动时探测一次，失败只降级不阻塞 IM 启动。
		if store, err := stickerstore.New(ctx, stickerstore.Config{
			Endpoint:        cfg.ObjectStorage.Endpoint,
			SignEndpoint:    cfg.ObjectStorage.PublicEndpoint,
			Region:          cfg.ObjectStorage.Region,
			Bucket:          cfg.ObjectStorage.Bucket,
			AccessKeyID:     cfg.ObjectStorage.AccessKeyID,
			SecretAccessKey: cfg.ObjectStorage.SecretAccessKey,
			SessionToken:    cfg.ObjectStorage.SessionToken,
			ForcePathStyle:  cfg.ObjectStorage.ForcePathStyle,
			PublicRead:      cfg.ObjectStorage.PublicRead,
		}); err != nil {
			log.ZWarn(ctx, "sticker object storage unavailable, falling back to embedded assets", err)
		} else {
			api.objects = store
		}
	}
	db, err := pg.OpenShared(ctx, cfg.Postgres)
	if err != nil {
		// Sticker catalog is additive; never block IM startup if its storage is unavailable.
		return api
	}
	api.db = db
	if err := api.syncCatalog(ctx); err != nil {
		// Keep the API available using the embedded catalog; user-state calls will surface DB errors.
		return api
	}
	return api
}

func (s *StickerApi) ready(c *gin.Context) bool {
	if s == nil || s.db == nil || s.db.Pool == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("sticker storage unavailable"))
		return false
	}
	return true
}

func userID(c *gin.Context) string { return strings.TrimSpace(mcontext.GetOpUserID(c)) }

func (s *StickerApi) syncCatalog(ctx context.Context) error {
	m, err := stickerlibrary.Load()
	if err != nil {
		return err
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, p := range m.Packs {
		if p.Status != "published" {
			continue
		}
		_, err := tx.Exec(ctx, `insert into im_sticker_pack
(pack_id,name,description,category,cover,version,author,source_url,license,attribution,license_notes,commercial_use,modification_allowed,redistribution_allowed,status,download_size,sticker_count,created_at,updated_at)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now(),now())
on conflict (pack_id) do update set name=excluded.name,description=excluded.description,category=excluded.category,cover=excluded.cover,
version=excluded.version,author=excluded.author,source_url=excluded.source_url,license=excluded.license,attribution=excluded.attribution,
license_notes=excluded.license_notes,commercial_use=excluded.commercial_use,modification_allowed=excluded.modification_allowed,
redistribution_allowed=excluded.redistribution_allowed,status=excluded.status,download_size=excluded.download_size,sticker_count=excluded.sticker_count,updated_at=now()`,
			p.PackID, p.Name, p.Description, p.Category, p.Cover, p.Version, p.Author, p.SourceURL, p.License, p.Attribution,
			p.LicenseNotes, p.CommercialUse, p.ModificationAllowed, p.RedistributionAllowed, p.Status, p.DownloadSize, p.StickerCount)
		if err != nil {
			return err
		}
		for i, st := range p.Stickers {
			_, err := tx.Exec(ctx, `insert into im_sticker_sticker
(asset_id,pack_id,sticker_id,alt_text,format,file_path,thumbnail_path,sha256,size_bytes,width,height,frame_count,duration_ms,sort_order)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
on conflict (asset_id) do update set alt_text=excluded.alt_text,format=excluded.format,file_path=excluded.file_path,
thumbnail_path=excluded.thumbnail_path,sha256=excluded.sha256,size_bytes=excluded.size_bytes,width=excluded.width,
height=excluded.height,frame_count=excluded.frame_count,duration_ms=excluded.duration_ms,sort_order=excluded.sort_order`,
				st.AssetID, p.PackID, st.StickerID, st.AltText, st.Format, st.File, st.Thumbnail, st.SHA256, st.Size,
				st.Width, st.Height, st.FrameCount, st.DurationMS, i)
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// --- signing and file serving ---

func (s *StickerApi) sign(path string, exp int64) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(path))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *StickerApi) signedURL(c *gin.Context, path string) string {
	exp := time.Now().Add(stickerURLTTL).Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sig", s.sign(path, exp))
	return "/sticker/file/" + strings.TrimPrefix(path, "/") + "?" + q.Encode()
}

func (s *StickerApi) fileURLForAsset(c *gin.Context, assetID string, thumbnail bool) (string, time.Duration, error) {
	cacheKey := assetID + "|" + strconv.FormatBool(thumbnail)
	if u, exp, ok := s.cachedURL(cacheKey); ok {
		return u, time.Until(time.UnixMilli(exp)), nil
	}
	// 1) 官方表情包：对象已迁移 -> 文件域名直链（长缓存）；未迁移 -> 二进制内嵌 + 短期签名（兼容旧数据）。
	if _, st, pth, ok := stickerlibrary.LookupAsset(assetID, thumbnail); ok {
		if s.objects != nil && s.db != nil {
			var key, thumbKey string
			err := s.db.Pool.QueryRow(c.Request.Context(),
				`select coalesce(object_key,''), coalesce(thumbnail_object_key,'') from im_sticker_sticker where asset_id=$1`,
				st.AssetID).Scan(&key, &thumbKey)
			if err == nil {
				if thumbnail {
					key = thumbKey
				}
				if key != "" {
					if u, perr := s.objects.Presign(c.Request.Context(), key, stickerstore.OfficialURLTTL); perr == nil {
						s.rememberURL(cacheKey, u, stickerstore.OfficialURLTTL)
						return u, stickerstore.OfficialURLTTL, nil
					}
				}
			}
		}
		return s.signedURL(c, pth), stickerURLTTL, nil
	}

	// 2) 用户自定义表情：对象在用户自己的 sticker 前缀下，签名短期有效。
	var objectKey, legacyURL string
	err := s.db.Pool.QueryRow(c.Request.Context(),
		`select coalesce(object_key,''), url from im_sticker_custom_asset where asset_id=$1`, assetID).
		Scan(&objectKey, &legacyURL)
	if err != nil {
		return "", 0, err
	}
	if objectKey != "" && s.objects != nil {
		if u, perr := s.objects.Presign(c.Request.Context(), objectKey, stickerstore.CustomURLTTL); perr == nil {
			s.rememberURL(cacheKey, u, stickerstore.CustomURLTTL)
			return u, stickerstore.CustomURLTTL, nil
		}
	}
	// 老数据：url 指向聊天图片对象，仍然可用（只是不带表情包专属缓存策略）。
	return legacyURL, stickerURLTTL, nil
}

func (s *StickerApi) cachedURL(key string) (string, int64, bool) {
	s.urlMu.Lock()
	defer s.urlMu.Unlock()
	e, ok := s.urlCache[key]
	if !ok || time.Now().UnixMilli() > e.expiresAtMs {
		return "", 0, false
	}
	return e.url, e.expiresAtMs, true
}

func (s *StickerApi) rememberURL(key, u string, ttl time.Duration) {
	// 提前 2 分钟过期，避免把「刚好过期」的链接发给客户端。
	exp := time.Now().Add(ttl - 2*time.Minute).UnixMilli()
	s.urlMu.Lock()
	defer s.urlMu.Unlock()
	if s.urlCache == nil || len(s.urlCache) > 4096 {
		s.urlCache = make(map[string]stickerURLCacheEntry, 256)
	}
	s.urlCache[key] = stickerURLCacheEntry{url: u, expiresAtMs: exp}
}

// assetCacheKey returns the content hash clients should use as their cache key.
// It is best-effort: an unknown asset simply returns an empty key.
func (s *StickerApi) assetCacheKey(c *gin.Context, assetID string) string {
	if _, st, _, ok := stickerlibrary.LookupAsset(assetID, false); ok {
		return st.SHA256
	}
	if s.db == nil {
		return ""
	}
	var sha string
	if err := s.db.Pool.QueryRow(c.Request.Context(),
		`select coalesce(sha256,'') from im_sticker_custom_asset where asset_id=$1`, assetID).Scan(&sha); err != nil {
		return ""
	}
	return sha
}

// File serves a signed official catalog asset. Range requests are supported by ServeContent.
//
// 迁移完成后这条路由只做「302 到文件域名」，二进制不再经过 API；对象尚未迁移的资产仍然由
// 内嵌资源直接返回，保证旧客户端（相对 URL）在迁移期间不断图。
func (s *StickerApi) File(c *gin.Context) {
	path := strings.TrimPrefix(c.Param("path"), "/")
	pack, sticker, ok := stickerlibrary.LookupByFile(path)
	if !ok {
		c.String(http.StatusNotFound, "sticker asset not found")
		return
	}
	exp, err1 := strconv.ParseInt(c.Query("exp"), 10, 64)
	sig := c.Query("sig")
	if err1 != nil || time.Now().Unix() > exp || !hmac.Equal([]byte(sig), []byte(s.sign(path, exp))) {
		c.String(http.StatusForbidden, "sticker asset link expired or invalid")
		return
	}
	// 已迁移到对象存储：302 到文件域名（Nginx -> RustFS），API 不再承受表情包流量。
	if s.objects != nil && s.db != nil {
		var key string
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select coalesce(object_key,'') from im_sticker_sticker where asset_id=$1 and (thumbnail_path=$2 or file_path=$2)`,
			sticker.AssetID, path).Scan(&key); err == nil && key != "" {
			if u, perr := s.objects.Presign(c.Request.Context(), key, stickerstore.OfficialURLTTL); perr == nil {
				c.Redirect(http.StatusFound, u)
				return
			}
		}
	}
	body, err := stickerlibrary.ReadFile(path)
	if err != nil {
		c.String(http.StatusNotFound, "sticker asset not found")
		return
	}
	contentType := mime.TypeByExtension(filepath.Ext(path))
	if contentType == "" {
		switch sticker.Format {
		case "gif":
			contentType = "image/gif"
		case "webp", "webp_animated":
			contentType = "image/webp"
		default:
			contentType = "image/png"
		}
	}
	c.Header("Content-Type", contentType)
	c.Header("Cache-Control", "private, max-age=86400")
	c.Header("ETag", `"`+sticker.SHA256+`"`)
	c.Header("X-AIM-Sticker-Pack", pack.PackID)
	c.Header("X-AIM-Sticker-SHA256", sticker.SHA256)
	http.ServeContent(c.Writer, c.Request, filepath.Base(path), time.Time{}, bytes.NewReader(body))
}

// AssetURL resolves a stable sticker asset ID to a short-lived accessible URL.
func (s *StickerApi) AssetURL(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if userID(c) == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		AssetID   string `json:"assetID"`
		Thumbnail bool   `json:"thumbnail"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	req.AssetID = strings.TrimSpace(req.AssetID)
	if req.AssetID == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("assetID is required"))
		return
	}
	u, ttl, err := s.fileURLForAsset(c, req.AssetID, req.Thumbnail)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiresp.GinSuccess(c, gin.H{"assetID": req.AssetID, "url": "", "status": "unavailable"})
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{
		"assetID":   req.AssetID,
		"url":       u,
		"expiresIn": int(ttl.Seconds()),
		// cacheKey 是内容哈希：客户端应以 (assetID, cacheKey) 作为本地缓存键，
		// 而不是用带签名的 URL，否则签名一换就会重复下载同一个文件。
		"cacheKey": s.assetCacheKey(c, req.AssetID),
	})
}

func catalogAssetDTO(p stickerlibrary.Pack, st stickerlibrary.StickerAsset) stickerAssetDTO {
	return stickerAssetDTO{
		AssetID: st.AssetID, PackID: p.PackID, StickerID: st.StickerID, AltText: st.AltText,
		Format: st.Format, Width: st.Width, Height: st.Height, FrameCount: st.FrameCount,
		DurationMS: st.DurationMS, Animated: st.Animated, Version: p.Version, Size: st.Size,
		SHA256: st.SHA256, Thumbnail: st.Thumbnail, Source: "official",
	}
}

type packDTO struct {
	PackID                string            `json:"packID"`
	Name                  string            `json:"name"`
	Description           string            `json:"description"`
	Category              string            `json:"category"`
	CoverAssetID          string            `json:"coverAssetID"`
	Cover                 string            `json:"cover"`
	Version               int               `json:"version"`
	Author                string            `json:"author"`
	SourceURL             string            `json:"sourceURL"`
	License               string            `json:"license"`
	Attribution           string            `json:"attribution"`
	LicenseNotes          string            `json:"licenseNotes,omitempty"`
	CommercialUse         bool              `json:"commercialUse"`
	ModificationAllowed   bool              `json:"modificationAllowed"`
	RedistributionAllowed bool              `json:"redistributionAllowed"`
	DownloadSize          int64             `json:"downloadSize"`
	StickerCount          int               `json:"stickerCount"`
	CreatedAt             string            `json:"createdAt"`
	UpdatedAt             string            `json:"updatedAt"`
	Installed             bool              `json:"installed"`
	SortOrder             int               `json:"sortOrder"`
	Stickers              []stickerAssetDTO `json:"stickers,omitempty"`
}

func toPackDTO(p stickerlibrary.Pack, installed bool, sort int, withStickers bool) packDTO {
	dto := packDTO{
		PackID: p.PackID, Name: p.Name, Description: p.Description, Category: p.Category, Cover: p.Cover,
		Version: p.Version, Author: p.Author, SourceURL: p.SourceURL, License: p.License, Attribution: p.Attribution,
		LicenseNotes: p.LicenseNotes, CommercialUse: p.CommercialUse, ModificationAllowed: p.ModificationAllowed,
		RedistributionAllowed: p.RedistributionAllowed, DownloadSize: p.DownloadSize, StickerCount: p.StickerCount,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Installed: installed, SortOrder: sort,
	}
	if len(p.Stickers) > 0 {
		dto.CoverAssetID = p.Stickers[0].AssetID
	}
	if withStickers {
		dto.Stickers = make([]stickerAssetDTO, 0, len(p.Stickers))
		for _, st := range p.Stickers {
			dto.Stickers = append(dto.Stickers, catalogAssetDTO(p, st))
		}
	}
	return dto
}

func (s *StickerApi) installedMap(ctx context.Context, uid string) map[string]int {
	out := map[string]int{}
	if uid == "" || s.db == nil {
		return out
	}
	rows, err := s.db.Pool.Query(ctx, `select pack_id, sort_order from im_sticker_user_pack where user_id=$1`, uid)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var order int
		if rows.Scan(&id, &order) == nil {
			out[id] = order
		}
	}
	return out
}

// ListPacks returns the published official catalog with this user's installation state.
func (s *StickerApi) ListPacks(c *gin.Context) {
	summaries, err := stickerlibrary.List()
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	var req struct {
		Category string `json:"category"`
	}
	_ = bindOptionalJSON(c, &req)
	if !s.ready(c) {
		return
	}
	installed := s.installedMap(c.Request.Context(), userID(c))
	packs := make([]packDTO, 0, len(summaries))
	categories := make([]string, 0, 8)
	seen := map[string]bool{}
	for _, sm := range summaries {
		p, ok := stickerlibrary.GetPack(sm.PackID)
		if !ok {
			continue
		}
		if req.Category != "" && p.Category != req.Category {
			continue
		}
		order, ok := installed[p.PackID]
		dto := toPackDTO(p, ok, order, false)
		dto.CoverAssetID = sm.CoverAssetID
		packs = append(packs, dto)
		if !seen[p.Category] {
			seen[p.Category] = true
			categories = append(categories, p.Category)
		}
	}
	apiresp.GinSuccess(c, gin.H{"packs": packs, "categories": categories})
}

func (s *StickerApi) PackDetail(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	var req struct {
		PackID string `json:"packID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	p, ok := stickerlibrary.GetPack(strings.TrimSpace(req.PackID))
	if !ok {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("sticker pack not found"))
		return
	}
	installed := s.installedMap(c.Request.Context(), userID(c))
	order, ins := installed[p.PackID]
	apiresp.GinSuccess(c, gin.H{"pack": toPackDTO(p, ins, order, true)})
}

func (s *StickerApi) Updates(c *gin.Context) {
	summaries, err := stickerlibrary.List()
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	var req struct {
		KnownVersions map[string]int `json:"knownVersions"`
	}
	_ = bindOptionalJSON(c, &req)
	updates := make([]gin.H, 0)
	for _, sm := range summaries {
		if req.KnownVersions[sm.PackID] != sm.Version {
			updates = append(updates, gin.H{"packID": sm.PackID, "version": sm.Version, "downloadSize": sm.DownloadSize})
		}
	}
	apiresp.GinSuccess(c, gin.H{"updates": updates, "generatedAt": time.Now().UTC().Format(time.RFC3339)})
}

func (s *StickerApi) UserPacks(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select pack_id from im_sticker_user_pack where user_id=$1 order by sort_order asc, created_at asc`, uid)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	packs := make([]packDTO, 0)
	idx := 0
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			continue
		}
		if p, ok := stickerlibrary.GetPack(id); ok {
			packs = append(packs, toPackDTO(p, true, idx, true))
			idx++
		}
	}
	apiresp.GinSuccess(c, gin.H{"packs": packs})
}

// AddPack installs a pack for the current user. Idempotent.
func (s *StickerApi) AddPack(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		PackID string `json:"packID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	if _, ok := stickerlibrary.GetPack(req.PackID); !ok {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("sticker pack not found"))
		return
	}
	ctx := c.Request.Context()
	_, err := s.db.Pool.Exec(ctx, `insert into im_sticker_user_pack(user_id, pack_id, sort_order)
values ($1::varchar, $2::varchar, (select coalesce(max(sort_order),-1)+1 from im_sticker_user_pack where user_id = $1::varchar))
on conflict (user_id,pack_id) do nothing`, uid, req.PackID)
	if err != nil {
		log.ZError(c, "sticker add pack failed", err)
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	p, _ := stickerlibrary.GetPack(req.PackID)
	apiresp.GinSuccess(c, gin.H{"packID": req.PackID, "installed": true, "pack": toPackDTO(p, true, 0, true)})
}

// RemovePack only removes the user's installation. Official catalog assets stay resolvable,
// so historical Sticker messages continue to render.
func (s *StickerApi) RemovePack(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		PackID string `json:"packID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	_, err := s.db.Pool.Exec(c.Request.Context(), `delete from im_sticker_user_pack where user_id=$1 and pack_id=$2`, uid, req.PackID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"packID": req.PackID, "installed": false})
}

func (s *StickerApi) ReorderPacks(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		PackIDs []string `json:"packIDs"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	if len(req.PackIDs) > 200 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("too many packs"))
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for i, id := range req.PackIDs {
		if _, err = tx.Exec(ctx, `update im_sticker_user_pack set sort_order=$3, updated_at=now() where user_id=$1 and pack_id=$2`, uid, id, i); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
	}
	if err = tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"packIDs": req.PackIDs})
}

type favoriteDTO struct {
	stickerAssetDTO
	CreatedAt string `json:"createdAt"`
}

func (s *StickerApi) resolveAssetDTO(ctx context.Context, assetID, packID, stickerID string) (stickerAssetDTO, bool) {
	if p, st, _, ok := stickerlibrary.LookupAsset(assetID, false); ok {
		return catalogAssetDTO(p, st), true
	}
	var dto stickerAssetDTO
	var urlStr string
	err := s.db.Pool.QueryRow(ctx, `select asset_id, format, alt_text, width, height, size_bytes, sha256, url from im_sticker_custom_asset where asset_id=$1`, assetID).
		Scan(&dto.AssetID, &dto.Format, &dto.AltText, &dto.Width, &dto.Height, &dto.Size, &dto.SHA256, &urlStr)
	if err != nil {
		return dto, false
	}
	dto.PackID = packID
	dto.StickerID = stickerID
	if dto.StickerID == "" {
		dto.StickerID = dto.AssetID
	}
	dto.Animated = dto.Format == "gif" || dto.Format == "webp_animated"
	dto.FrameCount = 1
	if dto.Animated {
		dto.FrameCount = 0
	}
	dto.Version = 1
	dto.Source = "custom"
	dto.Thumbnail = urlStr
	return dto, true
}

func (s *StickerApi) Favorites(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select asset_id, pack_id, sticker_id, to_char(created_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') from im_sticker_favorite where user_id=$1 order by created_at desc limit 300`, uid)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := make([]favoriteDTO, 0)
	for rows.Next() {
		var aid, pid, sid, created string
		if rows.Scan(&aid, &pid, &sid, &created) != nil {
			continue
		}
		dto, ok := s.resolveAssetDTO(c.Request.Context(), aid, pid, sid)
		if !ok {
			continue
		} // stale/unavailable asset degrades by omission, does not fail whole list
		out = append(out, favoriteDTO{stickerAssetDTO: dto, CreatedAt: created})
	}
	apiresp.GinSuccess(c, gin.H{"favorites": out})
}

// AddFavorite is idempotent on (user, asset).
func (s *StickerApi) AddFavorite(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		AssetID   string `json:"assetID"`
		PackID    string `json:"packID"`
		StickerID string `json:"stickerID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	req.AssetID = strings.TrimSpace(req.AssetID)
	dto, ok := s.resolveAssetDTO(c.Request.Context(), req.AssetID, req.PackID, req.StickerID)
	if !ok {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("sticker asset not found"))
		return
	}
	_, err := s.db.Pool.Exec(c.Request.Context(), `insert into im_sticker_favorite(user_id,asset_id,pack_id,sticker_id)
values ($1,$2,$3,$4) on conflict (user_id,asset_id) do nothing`, uid, dto.AssetID, dto.PackID, dto.StickerID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"favorited": true, "asset": dto})
}

func (s *StickerApi) RemoveFavorite(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		AssetID string `json:"assetID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	_, err := s.db.Pool.Exec(c.Request.Context(), `delete from im_sticker_favorite where user_id=$1 and asset_id=$2`, uid, strings.TrimSpace(req.AssetID))
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"assetID": req.AssetID, "favorited": false})
}

func (s *StickerApi) Recent(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select asset_id, pack_id, sticker_id, use_count, to_char(used_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') from im_sticker_recent where user_id=$1 order by used_at desc limit 60`, uid)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	type recentDTO struct {
		stickerAssetDTO
		UsedAt   string `json:"usedAt"`
		UseCount int    `json:"useCount"`
	}
	out := make([]recentDTO, 0)
	for rows.Next() {
		var aid, pid, sid, used string
		var count int
		if rows.Scan(&aid, &pid, &sid, &count, &used) != nil {
			continue
		}
		dto, ok := s.resolveAssetDTO(c.Request.Context(), aid, pid, sid)
		if !ok {
			continue
		}
		out = append(out, recentDTO{stickerAssetDTO: dto, UsedAt: used, UseCount: count})
	}
	apiresp.GinSuccess(c, gin.H{"recent": out})
}

// ReportRecent records a successfully sent sticker. Idempotent per (user, asset) with usage bump.
func (s *StickerApi) ReportRecent(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		AssetID   string `json:"assetID"`
		PackID    string `json:"packID"`
		StickerID string `json:"stickerID"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	dto, ok := s.resolveAssetDTO(c.Request.Context(), req.AssetID, req.PackID, req.StickerID)
	if !ok {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("sticker asset not found"))
		return
	}
	_, err := s.db.Pool.Exec(c.Request.Context(), `insert into im_sticker_recent(user_id,asset_id,pack_id,sticker_id,used_at,use_count)
values ($1,$2,$3,$4,now(),1)
on conflict (user_id,asset_id) do update set used_at=now(), use_count=im_sticker_recent.use_count+1, pack_id=excluded.pack_id, sticker_id=excluded.sticker_id`,
		uid, dto.AssetID, dto.PackID, req.StickerID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"recorded": true, "asset": dto})
}

// CreateCustomAsset turns an already-uploaded AIM object into a stable personal sticker asset.
//
// 安全边界（改造前这里可以直接传任意 URL 就入库）：
//  1. URL 必须指向 AIM 自己的对象存储（文件域名 / aim 桶，或 API 的 /object/<name>）。
//  2. 通过 im_object 校验对象归属，只允许把「自己上传的图片」做成表情。
//  3. 服务端把字节读回来做真实内容校验（MIME/尺寸/帧数/时长/sha256），不信任客户端声明。
//  4. 最终只持久化稳定 object_key + 校验后的元数据，消息与收藏都引用 asset_id。
func (s *StickerApi) CreateCustomAsset(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		URL        string `json:"url"`
		Format     string `json:"format"`
		AltText    string `json:"altText"`
		Width      int    `json:"width"`
		Height     int    `json:"height"`
		Size       int64  `json:"size"`
		SHA256     string `json:"sha256"`
		SourceType string `json:"sourceType"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" || len(req.URL) > 4096 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("url is required"))
		return
	}
	parsed, err := url.Parse(req.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("url must be http(s)"))
		return
	}

	objectKey, err := s.resolveUploadedObjectKey(c, uid, req.URL)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if s.objects == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("sticker object storage unavailable"))
		return
	}

	data, err := s.objects.Get(c.Request.Context(), objectKey, stickerstore.MaxFileBytes)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("read sticker object: "+err.Error()))
		return
	}
	info, err := stickerstore.Validate(data, req.Format)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}

	req.AltText = strings.TrimSpace(req.AltText)
	if req.AltText == "" {
		req.AltText = "自定义表情"
	}
	if len([]rune(req.AltText)) > 80 {
		req.AltText = string([]rune(req.AltText)[:80])
	}
	sum := sha256.Sum256([]byte(uid + "\n" + objectKey))
	assetID := "custom_" + hex.EncodeToString(sum[:12])
	sourceType := req.SourceType
	if sourceType == "" {
		sourceType = "chat_image"
	}
	_, err = s.db.Pool.Exec(c.Request.Context(), `insert into im_sticker_custom_asset
(asset_id,owner_user_id,url,object_key,mime_type,format,alt_text,width,height,size_bytes,sha256,source_type)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
on conflict (asset_id) do update set alt_text=excluded.alt_text, format=excluded.format, width=excluded.width,
height=excluded.height, size_bytes=excluded.size_bytes, sha256=excluded.sha256, object_key=excluded.object_key,
mime_type=excluded.mime_type, status='active', deleted_at=null`,
		assetID, uid, req.URL, objectKey, info.MIME, info.Format, req.AltText, info.Width, info.Height, info.Bytes, info.SHA256, sourceType)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	dto, _ := s.resolveAssetDTO(c.Request.Context(), assetID, "custom", assetID)
	apiresp.GinSuccess(c, gin.H{"asset": dto})
}

// resolveUploadedObjectKey maps a client-supplied URL to an object key the user actually owns.
//
// 允许两种入口：
//   - https://api.aim.alsoapp.com/object/<name>  -> 聊天图片（im_object 记录归属）
//   - https://file.aim.alsoapp.com/aim/sticker/custom/<uid>/... -> 已经属于该用户的表情对象
func (s *StickerApi) resolveUploadedObjectKey(c *gin.Context, uid, raw string) (string, error) {
	ctx := c.Request.Context()
	if idx := strings.Index(raw, "/object/"); idx >= 0 {
		name := strings.SplitN(raw[idx+len("/object/"):], "?", 2)[0]
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			return "", fmt.Errorf("invalid object url")
		}
		var owner, key string
		var size int64
		err := s.db.Pool.QueryRow(ctx, `select user_id, key, size from im_object where name=$1`, name).
			Scan(&owner, &key, &size)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", fmt.Errorf("object not found in AIM storage")
			}
			return "", fmt.Errorf("read object record: %w", err)
		}
		if owner != uid {
			return "", fmt.Errorf("cannot use another user's image as a sticker")
		}
		if size <= 0 || size > stickerstore.MaxFileBytes {
			return "", fmt.Errorf("image size %d exceeds sticker limit %d", size, stickerstore.MaxFileBytes)
		}
		return key, nil
	}
	if s.objects == nil {
		return "", fmt.Errorf("sticker object storage unavailable")
	}
	key, err := s.objects.KeyFromPublicURL(raw)
	if err != nil {
		return "", fmt.Errorf("url must point to AIM object storage")
	}
	if !strings.HasPrefix(key, "sticker/custom/"+uid+"/") {
		return "", fmt.Errorf("cannot use another user's sticker object")
	}
	return key, nil
}

// Keep io imported for request decoding helpers used by tests.
var _ = io.EOF
var _ = fmt.Sprintf
