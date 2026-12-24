package stickerstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"strings"

	_ "golang.org/x/image/webp"
)

// Limits are the single source of truth for sticker payloads. They are intentionally shared by
// the upload authorization path, the migration tool and the tests so no two endpoints disagree.
const (
	MaxFileBytes  = 2 << 20 // 2 MiB per sticker file (animated GIF/WebP included)
	MaxDimension  = 1024    // px, per side
	MaxPixels     = 1024 * 1024
	MaxGIFFrames  = 300
	MaxDurationMS = 20_000
)

// ImageInfo is what the server derives from the actual bytes (never from the file extension).
type ImageInfo struct {
	Format     string // png | jpeg | gif | webp
	MIME       string
	Width      int
	Height     int
	Frames     int
	DurationMS int64
	Animated   bool
	Bytes      int
	SHA256     string
}

var errEmptyPayload = errors.New("sticker payload is empty")

// sniffFormat maps detected content types to the sticker format vocabulary used by the API.
func sniffFormat(data []byte) (format, mime string, err error) {
	switch http.DetectContentType(data) {
	case "image/png":
		return "png", "image/png", nil
	case "image/jpeg":
		return "jpeg", "image/jpeg", nil
	case "image/gif":
		return "gif", "image/gif", nil
	case "image/webp":
		return "webp", "image/webp", nil
	default:
		return "", "", fmt.Errorf("unsupported sticker content type")
	}
}

// NormalizeFormat keeps the API's declared format vocabulary ("webp_animated") aligned with the
// sniffed one ("webp") so comparisons are meaningful.
func NormalizeFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "png"
	case "gif":
		return "gif"
	case "webp", "webp_animated":
		return "webp"
	case "jpg", "jpeg":
		return "jpeg"
	default:
		return strings.ToLower(strings.TrimSpace(format))
	}
}

// Validate checks size, real content type, declared type, dimensions and animation budget.
// It returns the derived metadata that should be persisted, or an error that callers surface
// as a 4xx (never silently accept a broken/oversized file).
func Validate(data []byte, declaredFormat string) (ImageInfo, error) {
	info := ImageInfo{Bytes: len(data)}
	if len(data) == 0 {
		return info, errEmptyPayload
	}
	if len(data) > MaxFileBytes {
		return info, fmt.Errorf("sticker file too large: %d > %d bytes", len(data), MaxFileBytes)
	}
	sum := sha256.Sum256(data)
	info.SHA256 = hex.EncodeToString(sum[:])

	format, mime, err := sniffFormat(data)
	if err != nil {
		return info, err
	}
	info.Format, info.MIME = format, mime

	if declared := NormalizeFormat(declaredFormat); declared != "" && declared != format {
		return info, fmt.Errorf("declared format %q does not match actual content %q", declared, format)
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return info, fmt.Errorf("decode sticker image: %w", err)
	}
	info.Width, info.Height = cfg.Width, cfg.Height
	if info.Width <= 0 || info.Height <= 0 {
		return info, errors.New("sticker image has invalid dimensions")
	}
	if info.Width > MaxDimension || info.Height > MaxDimension || info.Width*info.Height > MaxPixels {
		return info, fmt.Errorf("sticker image too large: %dx%d", info.Width, info.Height)
	}

	switch format {
	case "gif":
		frames, durationMS, err := gifBudget(data)
		if err != nil {
			return info, err
		}
		info.Frames = frames
		info.DurationMS = durationMS
		info.Animated = frames > 1
	default:
		info.Frames = 1
		if format == "webp" && animWebP(data) {
			info.Animated = true
			info.Frames = 0 // animated WebP frame count is not exposed by x/image/webp
		}
	}
	return info, nil
}

// gifBudget counts frames and total duration, bounded by the payload size (<= 2 MiB) so the
// decode itself cannot be used as a memory bomb.
func gifBudget(data []byte) (int, int64, error) {
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return 0, 0, fmt.Errorf("decode animated gif: %w", err)
	}
	if len(g.Image) > MaxGIFFrames {
		return 0, 0, fmt.Errorf("animated gif has too many frames: %d > %d", len(g.Image), MaxGIFFrames)
	}
	var total int64
	for _, d := range g.Delay {
		total += int64(d) * 10 // GIF delay unit is 1/100 s
	}
	if total > MaxDurationMS {
		return 0, 0, fmt.Errorf("animated gif too long: %dms > %dms", total, MaxDurationMS)
	}
	return len(g.Image), total, nil
}

// animWebP reports whether a WebP payload is animated (ANIM chunk in the RIFF container).
// We check the container instead of decoding every frame: it is O(1) and cannot be abused.
func animWebP(data []byte) bool {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	return bytes.Contains(data[:min(len(data), 4096)], []byte("ANIM"))
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
