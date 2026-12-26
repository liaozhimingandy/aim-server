package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
// 表情包二进制只存在于对象存储（RustFS/S3）；API 只负责目录元数据、用户状态和签名直链，
// 不再内嵌图片、也不再从本地文件系统读取任何表情资源。
type StickerApi struct {
	db     *pg.DB
	secret []byte
	// objects 是表情包二进制的唯一真实来源（RustFS）。
	objects *stickerstore.Store

	// urlCache 缓存「assetID -> 已签好名的文件域名 URL」，避免表情面板一次打开就打上百次签名。
	urlMu    sync.Mutex
	urlCache map[string]stickerURLCacheEntry
}

type stickerURLCacheEntry struct {
	url         string
	expiresAtMs int64
}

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
		createdAt, updatedAt := manifestTime(p.CreatedAt), manifestTime(p.UpdatedAt)
		// created_at 只在首次插入时写入：市场「最新」排序依赖上架时间，不能被每次启动同步刷成 now()。
		_, err := tx.Exec(ctx, `insert into im_sticker_pack
(pack_id,name,description,category,cover,version,author,source_url,license,attribution,license_notes,commercial_use,modification_allowed,redistribution_allowed,status,download_size,sticker_count,created_at,updated_at)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
on conflict (pack_id) do update set name=excluded.name,description=excluded.description,category=excluded.category,cover=excluded.cover,
version=excluded.version,author=excluded.author,source_url=excluded.source_url,license=excluded.license,attribution=excluded.attribution,
license_notes=excluded.license_notes,commercial_use=excluded.commercial_use,modification_allowed=excluded.modification_allowed,
redistribution_allowed=excluded.redistribution_allowed,status=excluded.status,download_size=excluded.download_size,sticker_count=excluded.sticker_count,updated_at=excluded.updated_at`,
			p.PackID, p.Name, p.Description, p.Category, p.Cover, p.Version, p.Author, p.SourceURL, p.License, p.Attribution,
			p.LicenseNotes, p.CommercialUse, p.ModificationAllowed, p.RedistributionAllowed, p.Status, p.DownloadSize, p.StickerCount,
			createdAt, updatedAt)
		if err != nil {
			return err
		}
		for i, st := range p.Stickers {
			_, err := tx.Exec(ctx, `insert into im_sticker_sticker
(asset_id,pack_id,sticker_id,alt_text,format,sha256,size_bytes,width,height,frame_count,duration_ms,sort_order)
values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
on conflict (asset_id) do update set alt_text=excluded.alt_text,format=excluded.format,
sha256=excluded.sha256,size_bytes=excluded.size_bytes,width=excluded.width,
height=excluded.height,frame_count=excluded.frame_count,duration_ms=excluded.duration_ms,sort_order=excluded.sort_order`,
				st.AssetID, p.PackID, st.StickerID, st.AltText, st.Format, st.SHA256, st.Size,
				st.Width, st.Height, st.FrameCount, st.DurationMS, i)
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// manifestTime 解析内嵌清单里的 RFC3339 时间；缺失或格式非法时回退到当前时间，
// 保证目录同步不会因为清单时间字段缺失而失败。
func manifestTime(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return t.UTC()
	}
	return time.Now().UTC()
}

// --- 表情市场查询（分类 / 搜索 / 推荐·热门·最新 / 分页）------------------------------

// stickerMarketQuery 是市场列表的规范化查询条件。
type stickerMarketQuery struct {
	Category string
	Keyword  string
	Sort     string
	Page     int
	PageSize int
}

// stickerCategoryDTO 供客户端渲染分类导航与数量。
type stickerCategoryDTO struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

const (
	stickerDefaultPageSize = 20
	stickerMaxPageSize     = 50
)

// normalizeStickerMarketQuery 收敛外部输入：排序只允许 推荐/热门/最新，分页做上下限保护。
func normalizeStickerMarketQuery(category, keyword, sort string, page, pageSize int) stickerMarketQuery {
	q := stickerMarketQuery{
		Category: strings.TrimSpace(category),
		Keyword:  strings.TrimSpace(keyword),
		Sort:     strings.ToLower(strings.TrimSpace(sort)),
		Page:     page,
		PageSize: pageSize,
	}
	switch q.Sort {
	case "hot", "new", "recommend":
	default:
		q.Sort = "recommend"
	}
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = stickerDefaultPageSize
	}
	if q.PageSize > stickerMaxPageSize {
		q.PageSize = stickerMaxPageSize
	}
	return q
}

// stickerMarketOrder 只返回白名单里的排序片段，绝不把外部输入拼进 SQL。
func stickerMarketOrder(sort string) string {
	switch sort {
	case "hot":
		return "download_count desc, pack_id asc"
	case "new":
		return "created_at desc, pack_id asc"
	default:
		return "featured desc, sort_weight desc, download_count desc, pack_id asc"
	}
}

// escapeLike 转义 LIKE 元字符，避免用户输入的 % / _ 变成通配符。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

// stickerMarketWhere 生成 where 子句与占位参数（$1..$n 由调用方继续拼接）。
func stickerMarketWhere(q stickerMarketQuery) (string, []any) {
	parts := []string{"status = 'published'"}
	args := make([]any, 0, 3)
	if q.Category != "" {
		args = append(args, q.Category)
		parts = append(parts, fmt.Sprintf("category = $%d", len(args)))
	}
	if q.Keyword != "" {
		args = append(args, "%"+escapeLike(q.Keyword)+"%")
		n := len(args)
		parts = append(parts, fmt.Sprintf(
			"(name ilike $%d or description ilike $%d or author ilike $%d or pack_id ilike $%d)", n, n, n, n))
	}
	return "where " + strings.Join(parts, " and "), args
}

// --- 对象存储直链 ---------------------------------------------------------

func (s *StickerApi) fileURLForAsset(c *gin.Context, assetID string, thumbnail bool) (string, time.Duration, error) {
	cacheKey := assetID + "|" + strconv.FormatBool(thumbnail)
	if u, exp, ok := s.cachedURL(cacheKey); ok {
		return u, time.Until(time.UnixMilli(exp)), nil
	}
	// 1) 官方表情包：二进制只在对象存储里，按 asset_id 取 object_key 签直链。
	if _, st, _, ok := stickerlibrary.LookupAsset(assetID, thumbnail); ok {
		if s.objects == nil || s.db == nil {
			return "", 0, errors.New("sticker object storage unavailable")
		}
		var key, thumbKey string
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select coalesce(object_key,''), coalesce(thumbnail_object_key,'') from im_sticker_sticker where asset_id=$1`,
			st.AssetID).Scan(&key, &thumbKey); err != nil {
			return "", 0, err
		}
		if thumbnail && thumbKey != "" {
			key = thumbKey
		}
		if key == "" {
			// 目录里有、对象存储里没有：让错误显式暴露，而不是退回本地/内嵌资源。
			return "", 0, fmt.Errorf("sticker object missing for %s", st.AssetID)
		}
		u, perr := s.objects.Presign(c.Request.Context(), key, stickerstore.OfficialURLTTL)
		if perr != nil {
			return "", 0, perr
		}
		s.rememberURL(cacheKey, u, stickerstore.OfficialURLTTL)
		return u, stickerstore.OfficialURLTTL, nil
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
	return legacyURL, stickerstore.CustomURLTTL, nil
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

// File 处理历史相对路径链接（/sticker/file/<pack>/<name>）：只做 302 跳转到对象存储直链。
//
// 表情包图片已全部迁到对象存储，二进制不再内嵌、服务器上也不再保留图片文件，
// 因此这里没有任何本地/内嵌回退：对象缺失就返回 410，便于尽早暴露部署问题。
func (s *StickerApi) File(c *gin.Context) {
	path := strings.TrimPrefix(c.Param("path"), "/")
	if _, sticker, ok := stickerlibrary.LookupByFile(path); ok && s.objects != nil && s.db != nil {
		var key string
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select coalesce(nullif(thumbnail_object_key,''), nullif(object_key,''), '') from im_sticker_sticker where asset_id=$1`,
			sticker.AssetID).Scan(&key); err == nil && key != "" {
			if u, perr := s.objects.Presign(c.Request.Context(), key, stickerstore.OfficialURLTTL); perr == nil {
				c.Redirect(http.StatusFound, u)
				return
			}
		}
	}
	c.String(http.StatusGone, "sticker artwork moved to object storage")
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
	PackID                string `json:"packID"`
	Name                  string `json:"name"`
	Description           string `json:"description"`
	Category              string `json:"category"`
	CoverAssetID          string `json:"coverAssetID"`
	Cover                 string `json:"cover"`
	Version               int    `json:"version"`
	Author                string `json:"author"`
	SourceURL             string `json:"sourceURL"`
	License               string `json:"license"`
	Attribution           string `json:"attribution"`
	LicenseNotes          string `json:"licenseNotes,omitempty"`
	CommercialUse         bool   `json:"commercialUse"`
	ModificationAllowed   bool   `json:"modificationAllowed"`
	RedistributionAllowed bool   `json:"redistributionAllowed"`
	DownloadSize          int64  `json:"downloadSize"`
	StickerCount          int    `json:"stickerCount"`
	CreatedAt             string `json:"createdAt"`
	UpdatedAt             string `json:"updatedAt"`
	Installed             bool   `json:"installed"`
	SortOrder             int    `json:"sortOrder"`
	// 市场运营字段（来自 im_sticker_pack，详情/列表都会带）
	Featured      bool              `json:"featured"`
	DownloadCount int64             `json:"downloadCount"`
	InstalledAt   string            `json:"installedAt,omitempty"`
	Stickers      []stickerAssetDTO `json:"stickers,omitempty"`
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

// ListPacks 返回表情市场目录：支持分类、关键词搜索、推荐/热门/最新排序与服务端分页。
//
// 目录元数据以数据库为准（推荐位、下载量、上架时间都在 im_sticker_pack 里），
// 表情内容仍从内嵌清单取，保证返回的 assetID 与对象存储中的对象一致。
func (s *StickerApi) ListPacks(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	var req struct {
		Category string `json:"category"`
		Keyword  string `json:"keyword"`
		Sort     string `json:"sort"`
		Page     int    `json:"page"`
		PageSize int    `json:"pageSize"`
	}
	_ = bindOptionalJSON(c, &req)
	q := normalizeStickerMarketQuery(req.Category, req.Keyword, req.Sort, req.Page, req.PageSize)
	ctx := c.Request.Context()
	where, args := stickerMarketWhere(q)

	var total int
	if err := s.db.Pool.QueryRow(ctx, "select count(*) from im_sticker_pack "+where, args...).Scan(&total); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}

	query := fmt.Sprintf(`select pack_id, featured, sort_weight, download_count, created_at, updated_at
  from im_sticker_pack %s
 order by %s
 limit $%d offset $%d`, where, stickerMarketOrder(q.Sort), len(args)+1, len(args)+2)
	rows, err := s.db.Pool.Query(ctx, query, append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()

	installed := s.installedMap(ctx, userID(c))
	packs := make([]packDTO, 0, q.PageSize)
	for rows.Next() {
		var id string
		var featured bool
		var weight int
		var downloads int64
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &featured, &weight, &downloads, &createdAt, &updatedAt); err != nil {
			continue
		}
		p, ok := stickerlibrary.GetPack(id)
		if !ok {
			continue
		}
		order, ins := installed[id]
		dto := toPackDTO(p, ins, order, false)
		dto.Featured = featured
		dto.DownloadCount = downloads
		dto.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		dto.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		packs = append(packs, dto)
	}

	categories, counts := s.marketCategories(ctx)
	apiresp.GinSuccess(c, gin.H{
		"packs":          packs,
		"categories":     categories,
		"categoryCounts": counts,
		"total":          total,
		"page":           q.Page,
		"pageSize":       q.PageSize,
		"hasMore":        q.Page*q.PageSize < total,
	})
}

// marketCategories 汇总已发布表情包的分类，供客户端渲染分类导航，避免各端各写一份分类表。
func (s *StickerApi) marketCategories(ctx context.Context) ([]string, []stickerCategoryDTO) {
	rows, err := s.db.Pool.Query(ctx,
		`select category, count(*) from im_sticker_pack
		  where status = 'published' and category <> ''
		  group by category order by count(*) desc, category asc`)
	if err != nil {
		return []string{}, []stickerCategoryDTO{}
	}
	defer rows.Close()
	names := make([]string, 0, 8)
	counts := make([]stickerCategoryDTO, 0, 8)
	for rows.Next() {
		var key string
		var n int
		if rows.Scan(&key, &n) == nil {
			names = append(names, key)
			counts = append(counts, stickerCategoryDTO{Key: key, Count: n})
		}
	}
	return names, counts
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
	dto := toPackDTO(p, ins, order, true)
	// 市场运营字段以数据库为准（清单只描述内容，不描述推荐位与热度）。
	var (
		featured  bool
		downloads int64
		createdAt time.Time
		updatedAt time.Time
	)
	if err := s.db.Pool.QueryRow(c.Request.Context(),
		`select featured, download_count, created_at, updated_at from im_sticker_pack where pack_id=$1`, p.PackID).
		Scan(&featured, &downloads, &createdAt, &updatedAt); err != nil {
		log.ZWarn(c, "sticker pack market fields query failed", err, "packID", p.PackID)
	} else {
		dto.Featured = featured
		dto.DownloadCount = downloads
		dto.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		dto.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	}
	if ins {
		var installedAt time.Time
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select created_at from im_sticker_user_pack where user_id=$1 and pack_id=$2`,
			userID(c), p.PackID).Scan(&installedAt); err == nil {
			dto.InstalledAt = installedAt.UTC().Format(time.RFC3339)
		}
	}
	apiresp.GinSuccess(c, gin.H{"pack": dto})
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
		`select pack_id, created_at from im_sticker_user_pack where user_id=$1 order by sort_order asc, created_at asc`, uid)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	packs := make([]packDTO, 0)
	idx := 0
	for rows.Next() {
		var id string
		var installedAt time.Time
		if rows.Scan(&id, &installedAt) != nil {
			continue
		}
		if p, ok := stickerlibrary.GetPack(id); ok {
			dto := toPackDTO(p, true, idx, true)
			dto.InstalledAt = installedAt.UTC().Format(time.RFC3339)
			packs = append(packs, dto)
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
	tag, err := s.db.Pool.Exec(ctx, `insert into im_sticker_user_pack(user_id, pack_id, sort_order)
values ($1::varchar, $2::varchar, (select coalesce(max(sort_order),-1)+1 from im_sticker_user_pack where user_id = $1::varchar))
on conflict (user_id,pack_id) do nothing`, uid, req.PackID)
	if err != nil {
		log.ZError(c, "sticker add pack failed", err)
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	// 只有「首次安装」才累加下载量：重复安装（幂等调用）不刷热度。
	if tag.RowsAffected() > 0 {
		if _, derr := s.db.Pool.Exec(ctx,
			`update im_sticker_pack set download_count = download_count + 1 where pack_id = $1`, req.PackID); derr != nil {
			log.ZWarn(ctx, "sticker download count bump failed", derr, "packID", req.PackID)
		}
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

// normalizeReorderPackIDs 清洗重排请求：去掉空串与首尾空白，拒绝重复 packID。
// 顺序即客户端期望的展示顺序，所以这里不能排序、不能去重后继续 —— 重复 ID 说明
// 客户端状态不一致，直接报错让问题暴露。
func normalizeReorderPackIDs(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			return nil, errors.New("duplicate packID")
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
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
	ids, normErr := normalizeReorderPackIDs(req.PackIDs)
	if normErr != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(normErr.Error()))
		return
	}
	ctx := c.Request.Context()
	// 只允许重排「当前真实安装」的表情包：客户端传了未安装的 packID 属于契约错误，
	// 直接拒绝，而不是静默跳过 —— 否则接口返回成功但排序其实没生效，属于假成功。
	if len(ids) > 0 {
		var installed int
		if qErr := s.db.Pool.QueryRow(ctx,
			`select count(*) from im_sticker_user_pack where user_id=$1 and pack_id = any($2::text[])`, uid, ids).Scan(&installed); qErr != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(qErr.Error()))
			return
		}
		if installed != len(ids) {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("pack not installed"))
			return
		}
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for i, id := range ids {
		if _, err = tx.Exec(ctx, `update im_sticker_user_pack set sort_order=$3, updated_at=now() where user_id=$1 and pack_id=$2`, uid, id, i); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
	}
	if err = tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"packIDs": ids})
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
