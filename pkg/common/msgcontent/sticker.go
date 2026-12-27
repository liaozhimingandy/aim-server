package msgcontent

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ValidateCustom validates the Custom (110) envelope. Non-sticker custom payloads stay opaque
// for forward compatibility; Sticker payloads receive a strict structured schema check.
func ValidateCustom(content []byte) error {
	obj, err := decodeObject(content)
	if err != nil {
		return fmt.Errorf("custom content must be a JSON object: %w", err)
	}
	// Legacy minimal sticker: {"customType":"sticker","url":"..."} (read compatibility only).
	if customType, _ := obj["customType"].(string); customType == "sticker" {
		return validateStickerPayload(obj, true)
	}
	// Standard SDK CustomElem envelope: {"data":"<json>","extension":"sticker","description":"[表情]"}.
	if ext, _ := obj["extension"].(string); strings.EqualFold(strings.TrimSpace(ext), "sticker") {
		raw, ok := obj["data"].(string)
		if !ok || strings.TrimSpace(raw) == "" {
			return fmt.Errorf("sticker custom message requires JSON string data")
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload == nil {
			return fmt.Errorf("sticker data must be a JSON object")
		}
		if ct, _ := payload["customType"].(string); ct != "" && ct != "sticker" {
			return fmt.Errorf("sticker data customType must be sticker")
		}
		return validateStickerPayload(payload, false)
	}
	// Some clients may put customType at the top level while using the data envelope.
	if raw, ok := obj["data"].(string); ok && strings.TrimSpace(raw) != "" {
		var payload map[string]any
		if json.Unmarshal([]byte(raw), &payload) == nil && payload != nil {
			if ct, _ := payload["customType"].(string); ct == "sticker" {
				return validateStickerPayload(payload, false)
			}
		}
	}
	return nil
}

func validateStickerPayload(p map[string]any, legacy bool) error {
	if legacy {
		// Old minimal stickers only set customType+url, while unrelated legacy custom
		// payloads may also use customType="sticker" with a data object. Keep both opaque
		// for backward compatibility; only new extension="sticker" messages are strict.
		return nil
	}
	assetID := stringField(p, "assetID")
	if assetID == "" {
		return fmt.Errorf("sticker requires assetID")
	}
	if len(assetID) > 160 {
		return fmt.Errorf("sticker assetID too long")
	}
	format := strings.ToLower(stringField(p, "format"))
	if format != "" {
		switch format {
		case "png", "webp", "gif", "webp_animated":
		default:
			return fmt.Errorf("unsupported sticker format %q", format)
		}
	}
	for _, key := range []string{"packID", "stickerID", "thumbnail", "altText"} {
		if len(stringField(p, key)) > 512 {
			return fmt.Errorf("sticker %s too long", key)
		}
	}
	if v, ok := p["version"]; ok {
		if n, ok := number(v); !ok || n < 0 || n > 1_000_000 {
			return fmt.Errorf("sticker version invalid")
		}
	}
	if len(stringField(p, "altText")) > 256 {
		return fmt.Errorf("sticker altText too long")
	}
	return nil
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}
