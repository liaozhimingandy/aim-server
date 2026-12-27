package msgcontent

import (
	"strings"
	"testing"
)

func TestStickerEnvelopeValid(t *testing.T) {
	content := `{"data":"{\"customType\":\"sticker\",\"schema\":1,\"packID\":\"aim_daily_01\",\"stickerID\":\"aim_daily_01_s01\",\"assetID\":\"aim_daily_01_s01\",\"format\":\"png\",\"thumbnail\":\"aim_daily_01/aim_daily_01_s01.png\",\"altText\":\"打招呼\",\"version\":1}","description":"[表情]","extension":"sticker"}`
	if err := Validate(110, []byte(content)); err != nil {
		t.Fatalf("valid sticker rejected: %v", err)
	}
}

func TestStickerEnvelopeRejectsMissingAssetID(t *testing.T) {
	content := `{"data":"{\"customType\":\"sticker\",\"packID\":\"p\"}","extension":"sticker"}`
	if err := Validate(110, []byte(content)); err == nil || !strings.Contains(err.Error(), "assetID") {
		t.Fatalf("expected assetID error, got %v", err)
	}
}

func TestStickerEnvelopeRejectsInvalidFormat(t *testing.T) {
	content := `{"data":"{\"customType\":\"sticker\",\"assetID\":\"a\",\"format\":\"svg\"}","extension":"sticker"}`
	if err := Validate(110, []byte(content)); err == nil {
		t.Fatal("expected invalid format error")
	}
}

func TestLegacyStickerURLAccepted(t *testing.T) {
	if err := Validate(110, []byte(`{"customType":"sticker","url":"https://example/a.png"}`)); err != nil {
		t.Fatalf("legacy sticker should remain readable: %v", err)
	}
}

func TestOtherCustomMessagesRemainOpaque(t *testing.T) {
	if err := Validate(110, []byte(`{"data":"hello","extension":"biz","description":"x"}`)); err != nil {
		t.Fatalf("non-sticker custom message should pass: %v", err)
	}
}
