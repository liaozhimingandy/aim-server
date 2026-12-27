package api

import "testing"

func TestAvatarImageType(t *testing.T) {
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0x4A, 0x46, 0x49, 0x46}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0x00, 0x00}
	webp := append([]byte("RIFF"), append([]byte{0x24, 0x00, 0x00, 0x00}, []byte("WEBP")...)...)
	gif := []byte("GIF89a\x01\x00\x01\x00")
	empty := []byte{}

	cases := []struct {
		name        string
		data        []byte
		wantExt     string
		wantType    string
		wantHandled bool
	}{
		{"jpeg", jpeg, ".jpg", "image/jpeg", true},
		{"png", png, ".png", "image/png", true},
		{"webp", webp, ".webp", "image/webp", true},
		{"gif 不支持", gif, "", "", false},
		{"空数据", empty, "", "", false},
	}
	for _, c := range cases {
		ext, ct, ok := avatarImageType(c.data)
		if ok != c.wantHandled || ext != c.wantExt || ct != c.wantType {
			t.Fatalf("%s: got (%q,%q,%v), want (%q,%q,%v)", c.name, ext, ct, ok, c.wantExt, c.wantType, c.wantHandled)
		}
	}
}
