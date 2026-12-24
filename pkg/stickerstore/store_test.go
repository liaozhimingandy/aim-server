package stickerstore

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"strings"
	"testing"
)

func tinyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func animatedGIF(t *testing.T, frames int) []byte {
	t.Helper()
	g := &gif.GIF{}
	for i := 0; i < frames; i++ {
		img := image.NewPaletted(image.Rect(0, 0, 16, 16), color.Palette{color.Black, color.White})
		g.Image = append(g.Image, img)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func TestKeyScheme(t *testing.T) {
	s := &Store{bucket: "aim"}

	key, err := s.KeyOfficial("aim_daily_01", "aim_daily_01_s01", "png")
	if err != nil {
		t.Fatalf("official key: %v", err)
	}
	if want := "sticker/official/aim_daily_01/aim_daily_01_s01.png"; key != want {
		t.Fatalf("official key = %q, want %q", key, want)
	}

	thumb, err := s.KeyOfficialThumb("aim_anim_gif_01", "aim_anim_gif_01_s01")
	if err != nil {
		t.Fatalf("thumb key: %v", err)
	}
	if want := "sticker/official/aim_anim_gif_01/aim_anim_gif_01_s01.thumb.png"; thumb != want {
		t.Fatalf("thumb key = %q, want %q", thumb, want)
	}

	custom, err := s.KeyCustom("u_daoii8jmpxym", "custom_abc123", "webp_animated")
	if err != nil {
		t.Fatalf("custom key: %v", err)
	}
	if want := "sticker/custom/u_daoii8jmpxym/custom_abc123.webp"; custom != want {
		t.Fatalf("custom key = %q, want %q", custom, want)
	}
}

func TestKeyRejectsBadInput(t *testing.T) {
	s := &Store{bucket: "aim"}
	cases := []struct{ name, pack, asset, format string }{
		{"path traversal", "../../etc", "a1", "png"},
		{"domain as pack", "file.aim.alsoapp.com", "a1", "png"},
		{"empty asset", "aim_daily_01", "", "png"},
		{"bad extension", "aim_daily_01", "a1", "exe"},
	}
	for _, c := range cases {
		if _, err := s.KeyOfficial(c.pack, c.asset, c.format); err == nil {
			t.Fatalf("%s: expected error", c.name)
		}
	}
	if _, err := s.KeyCustom("", "a1", "png"); err == nil {
		t.Fatal("empty user id must be rejected")
	}
}

func TestKeyFromPublicURL(t *testing.T) {
	s := &Store{bucket: "aim", publicBase: "https://file.aim.alsoapp.com"}

	key, err := s.KeyFromPublicURL("https://file.aim.alsoapp.com/aim/sticker/official/aim_daily_01/a1.png?X-Amz-Signature=x")
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if key != "sticker/official/aim_daily_01/a1.png" {
		t.Fatalf("key = %q", key)
	}

	if _, err := s.KeyFromPublicURL("https://evil.example.com/aim/sticker/official/p/a.png"); err == nil {
		t.Fatal("foreign host must be rejected")
	}
	if _, err := s.KeyFromPublicURL("https://file.aim.alsoapp.com/aim/u_abc/secret.png"); err == nil {
		t.Fatal("non-sticker namespace must be rejected")
	}
	if _, err := s.KeyFromPublicURL("http://10.0.0.5:9000/aim/sticker/official/p/a.png"); err == nil {
		t.Fatal("internal endpoint must be rejected")
	}
}

func TestValidatePNG(t *testing.T) {
	data := tinyPNG(t, 64, 48)
	info, err := Validate(data, "png")
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if info.Format != "png" || info.Width != 64 || info.Height != 48 || info.Frames != 1 {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.SHA256) != 64 {
		t.Fatalf("sha256 length = %d", len(info.SHA256))
	}
}

func TestValidateRejectsMismatch(t *testing.T) {
	pngData := tinyPNG(t, 32, 32)
	if _, err := Validate(pngData, "gif"); err == nil {
		t.Fatal("declared gif but actual png must be rejected")
	}
	if _, err := Validate(pngData, "webp_animated"); err == nil {
		t.Fatal("declared webp but actual png must be rejected")
	}
	if _, err := Validate([]byte("not an image"), "png"); err == nil {
		t.Fatal("non-image payload must be rejected")
	}
}

func TestValidateOversized(t *testing.T) {
	big := tinyPNG(t, 2000, 2000)
	if _, err := Validate(big, "png"); err == nil {
		t.Fatal("2000x2000 image must be rejected")
	}
	huge := make([]byte, MaxFileBytes+1)
	copy(huge, tinyPNG(t, 8, 8))
	if _, err := Validate(huge, "png"); err == nil {
		t.Fatal("payload over MaxFileBytes must be rejected")
	}
}

func TestValidateAnimatedGIF(t *testing.T) {
	data := animatedGIF(t, 3)
	info, err := Validate(data, "gif")
	if err != nil {
		t.Fatalf("validate gif: %v", err)
	}
	if !info.Animated || info.Frames != 3 {
		t.Fatalf("expected animated 3 frames, got %+v", info)
	}
	if info.DurationMS != 300 {
		t.Fatalf("duration = %d, want 300", info.DurationMS)
	}

	tooMany := animatedGIF(t, MaxGIFFrames+1)
	if _, err := Validate(tooMany, "gif"); err == nil {
		t.Fatal("gif over frame budget must be rejected")
	}
}

func TestHelpers(t *testing.T) {
	if got := ContentTypeFor("webp_animated"); got != "image/webp" {
		t.Fatalf("content type = %q", got)
	}
	if !strings.Contains(CacheControlFor(true), "immutable") {
		t.Fatal("official artwork must be immutably cacheable")
	}
	if strings.Contains(CacheControlFor(false), "immutable") {
		t.Fatal("custom stickers must not be immutable")
	}
}
