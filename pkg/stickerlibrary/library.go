// Package stickerlibrary embeds AIM's official sticker catalog metadata.
//
// 表情包图片本身不再随二进制发布：全部资源存放在对象存储（RustFS/S3），
// 由 im_sticker_sticker.object_key / thumbnail_object_key 指向，API 只返回签名直链。
// 这里内嵌的 manifest.json 仅作目录元数据（包名、尺寸、sha256、相对文件名），
// 用于启动时同步目录、以及旧链接 /sticker/file/<path> 到 asset_id 的映射。
//
// Artwork is original procedural work by AIM Sticker Studio and licensed CC BY 4.0.
package stickerlibrary

import (
	"embed"
	"encoding/json"
	"sort"
	"strings"
	"sync"
)

//go:embed assets/manifest.json
var assetsFS embed.FS

type StickerAsset struct {
	StickerID  string `json:"sticker_id"`
	AssetID    string `json:"asset_id"`
	AltText    string `json:"alt_text"`
	Format     string `json:"format"`
	File       string `json:"file"`
	Thumbnail  string `json:"thumbnail"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	FrameCount int    `json:"frame_count"`
	DurationMS int64  `json:"duration_ms"`
	Animated   bool   `json:"animated"`
}

type Pack struct {
	PackID                string         `json:"pack_id"`
	Name                  string         `json:"name"`
	Description           string         `json:"description"`
	Category              string         `json:"category"`
	Cover                 string         `json:"cover"`
	Version               int            `json:"version"`
	Author                string         `json:"author"`
	SourceURL             string         `json:"source_url"`
	License               string         `json:"license"`
	Attribution           string         `json:"attribution"`
	LicenseNotes          string         `json:"license_notes,omitempty"`
	CommercialUse         bool           `json:"commercial_use"`
	ModificationAllowed   bool           `json:"modification_allowed"`
	RedistributionAllowed bool           `json:"redistribution_allowed"`
	Status                string         `json:"status"`
	CreatedAt             string         `json:"created_at"`
	UpdatedAt             string         `json:"updated_at"`
	DownloadSize          int64          `json:"download_size"`
	StickerCount          int            `json:"sticker_count"`
	Stickers              []StickerAsset `json:"stickers,omitempty"`
}

type PackSummary struct {
	PackID                string `json:"pack_id"`
	Name                  string `json:"name"`
	Description           string `json:"description"`
	Category              string `json:"category"`
	Cover                 string `json:"cover"`
	CoverAssetID          string `json:"cover_asset_id"`
	Version               int    `json:"version"`
	Author                string `json:"author"`
	SourceURL             string `json:"source_url"`
	License               string `json:"license"`
	Attribution           string `json:"attribution"`
	CommercialUse         bool   `json:"commercial_use"`
	ModificationAllowed   bool   `json:"modification_allowed"`
	RedistributionAllowed bool   `json:"redistribution_allowed"`
	Status                string `json:"status"`
	CreatedAt             string `json:"created_at"`
	UpdatedAt             string `json:"updated_at"`
	DownloadSize          int64  `json:"download_size"`
	StickerCount          int    `json:"sticker_count"`
}

type Manifest struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at"`
	Packs         []Pack `json:"packs"`
}

var (
	once     sync.Once
	manifest *Manifest
	loadErr  error
	packs    map[string]Pack
	assets   map[string]assetRef
)

type assetRef struct {
	Pack        Pack
	Sticker     StickerAsset
	IsThumbnail bool
}

func load() {
	once.Do(func() {
		raw, err := assetsFS.ReadFile("assets/manifest.json")
		if err != nil {
			loadErr = err
			return
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			loadErr = err
			return
		}
		manifest = &m
		packs = make(map[string]Pack, len(m.Packs))
		assets = make(map[string]assetRef)
		for _, p := range m.Packs {
			if p.Status != "published" {
				continue
			}
			packs[p.PackID] = p
			for _, s := range p.Stickers {
				s.Animated = strings.Contains(s.Format, "animated") || s.Format == "gif"
				ref := assetRef{Pack: p, Sticker: s}
				assets[s.AssetID] = ref
				if s.Animated {
					assets[s.AssetID+"_thumb"] = assetRef{Pack: p, Sticker: s, IsThumbnail: true}
				}
			}
		}
	})
}

// Load returns the embedded manifest or an error if it is unavailable.
func Load() (*Manifest, error) {
	load()
	return manifest, loadErr
}

// List returns published pack summaries in a stable order.
func List() ([]PackSummary, error) {
	load()
	if loadErr != nil {
		return nil, loadErr
	}
	out := make([]PackSummary, 0, len(manifest.Packs))
	for _, p := range manifest.Packs {
		if p.Status != "published" {
			continue
		}
		coverID := ""
		if len(p.Stickers) > 0 {
			coverID = p.Stickers[0].AssetID
		}
		out = append(out, PackSummary{
			PackID: p.PackID, Name: p.Name, Description: p.Description, Category: p.Category,
			Cover: p.Cover, CoverAssetID: coverID, Version: p.Version, Author: p.Author,
			SourceURL: p.SourceURL, License: p.License, Attribution: p.Attribution,
			CommercialUse: p.CommercialUse, ModificationAllowed: p.ModificationAllowed,
			RedistributionAllowed: p.RedistributionAllowed, Status: p.Status,
			CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, DownloadSize: p.DownloadSize,
			StickerCount: p.StickerCount,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PackID < out[j].PackID })
	return out, nil
}

func GetPack(packID string) (Pack, bool) {
	load()
	p, ok := packs[packID]
	return p, ok
}

func LookupAsset(assetID string, thumbnail bool) (Pack, StickerAsset, string, bool) {
	load()
	key := strings.TrimSpace(assetID)
	if thumbnail {
		if ref, ok := assets[key+"_thumb"]; ok {
			return ref.Pack, ref.Sticker, ref.Sticker.Thumbnail, true
		}
	}
	ref, ok := assets[key]
	if !ok {
		return Pack{}, StickerAsset{}, "", false
	}
	path := ref.Sticker.File
	if thumbnail {
		path = ref.Sticker.Thumbnail
	}
	return ref.Pack, ref.Sticker, path, true
}

// LookupByFile validates a pack/file path against the signed manifest (no directory traversal).
// 仅用于把历史相对路径映射回 asset_id，随后由 API 302 到对象存储直链。
func LookupByFile(path string) (Pack, StickerAsset, bool) {
	load()
	path = strings.TrimPrefix(path, "/")
	for _, p := range packs {
		for _, s := range p.Stickers {
			if s.File == path || s.Thumbnail == path {
				return p, s, true
			}
		}
	}
	return Pack{}, StickerAsset{}, false
}
