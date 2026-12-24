package msgcontent

import (
	"strings"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
)

func v(contentType int32, content string) error {
	return Validate(contentType, []byte(content))
}

func TestValidateText(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{"plain chinese", "你好，世界", false},
		{"plain ascii", "hello", false},
		{"multiline", "line1\nline2", false},
		{"empty", "", true},
		{"spaces only", "   ", true},
		{"invalid utf8", string([]byte{0xff, 0xfe}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := v(constant.Text, tc.content)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate(text, %q) err = %v, wantErr = %v", tc.content, err, tc.wantErr)
			}
		})
	}
}

func TestValidatePicture(t *testing.T) {
	ok := []string{
		`{"url":"https://cdn/a.png"}`,
		`{"sourcePicture":{"url":"https://cdn/a.png"}}`,
		`{"uuid":"1","url":"https://cdn/a.png","width":800,"height":600,"size":10240,"type":"image/png"}`,
	}
	for _, content := range ok {
		if err := v(constant.Picture, content); err != nil {
			t.Fatalf("Validate(picture, %s) unexpected err: %v", content, err)
		}
	}

	bad := []string{
		`hello`,                // 纯文字冒充图片
		`{"fileName":"a.png"}`, // 没有任何 url
		`{"url":""}`,           // 空 url
		`{"url":"x"`,           // 非法 JSON
		`not json at all`,      // 非 JSON
	}
	for _, content := range bad {
		if err := v(constant.Picture, content); err == nil {
			t.Fatalf("Validate(picture, %s) expected error, got nil", content)
		}
	}
}

func TestValidateVoiceVideoFile(t *testing.T) {
	if err := v(constant.Voice, `{"url":"https://cdn/a.mp3","duration":3200}`); err != nil {
		t.Fatalf("voice with url should pass: %v", err)
	}
	if err := v(constant.Voice, `{"duration":3200}`); err == nil {
		t.Fatal("voice without url should fail")
	}
	if err := v(constant.Video, `{"videoUrl":"https://cdn/a.mp4","duration":12000}`); err != nil {
		t.Fatalf("video with videoUrl should pass: %v", err)
	}
	if err := v(constant.Video, `{"duration":12000}`); err == nil {
		t.Fatal("video without url should fail")
	}
	if err := v(constant.File, `{"url":"https://cdn/a.pdf","fileName":"a.pdf","fileSize":2048}`); err != nil {
		t.Fatalf("file with url should pass: %v", err)
	}
	if err := v(constant.File, `a.pdf`); err == nil {
		t.Fatal("bare file name should fail")
	}
}

func TestValidateLocation(t *testing.T) {
	if err := v(constant.Location, `{"latitude":22.5431,"longitude":114.0579,"description":"深圳"}`); err != nil {
		t.Fatalf("valid location should pass: %v", err)
	}
	if err := v(constant.Location, `{"latitude":"22.5431","longitude":"114.0579"}`); err != nil {
		t.Fatalf("string-form coordinates should pass: %v", err)
	}
	for _, content := range []string{
		`{"latitude":22.5431}`,
		`{"longitude":114.0579}`,
		`{"latitude":91,"longitude":0}`,
		`113.9,22.5`,
	} {
		if err := v(constant.Location, content); err == nil {
			t.Fatalf("invalid location %s should fail", content)
		}
	}
}

func TestValidateLocationMetadata(t *testing.T) {
	full := `{"latitude":22.5431,"longitude":114.0579,"description":"科技园","name":"科技园",
		"address":"深圳市南山区科技南路","coordinateSystem":"WGS84","horizontalAccuracy":15,"locationType":"static"}`
	if err := v(constant.Location, full); err != nil {
		t.Fatalf("full location should pass: %v", err)
	}
	// 旧客户端内容（无任何新字段）必须继续通过。
	if err := v(constant.Location, `{"latitude":22.5431,"longitude":114.0579}`); err != nil {
		t.Fatalf("legacy location should still pass: %v", err)
	}
	for _, bad := range []string{
		`{"latitude":22.5,"longitude":114.0,"coordinateSystem":"MARS"}`,
		`{"latitude":22.5,"longitude":114.0,"horizontalAccuracy":-1}`,
		`{"latitude":22.5,"longitude":114.0,"locationType":"moving"}`,
	} {
		if err := v(constant.Location, bad); err == nil {
			t.Fatalf("invalid location metadata should fail: %s", bad)
		}
	}
}

func TestValidateCardCustomAndOpaque(t *testing.T) {
	if err := v(constant.Card, `{"userID":"u_local_b","nickname":"Local B"}`); err != nil {
		t.Fatalf("card should pass: %v", err)
	}
	if err := v(constant.Card, `{}`); err == nil {
		t.Fatal("empty card should fail")
	}
	if err := v(constant.Custom, `{"anything":1}`); err != nil {
		t.Fatalf("custom json should pass: %v", err)
	}
	if err := v(constant.Custom, `plain`); err == nil {
		t.Fatal("custom must be json object")
	}
	// 通知类消息不校验内容形态。
	if err := v(constant.GroupDismissedNotification, ""); err != nil {
		t.Fatalf("notification should skip validation: %v", err)
	}
	if err := v(150, "legacy file type"); err != nil {
		t.Fatalf("unknown content type should skip validation: %v", err)
	}
}

func TestValidateAtText(t *testing.T) {
	// 106 是结构化 @ 消息：正文在 text，被 @ 的人在 atUserList。
	if err := v(constant.AtText, `{"text":"@Local B 看一下","atUserList":["u_local_b"]}`); err != nil {
		t.Fatalf("structured at message should pass: %v", err)
	}
	if err := v(constant.AtText, `{"text":"@all","atUserList":["AtAllTag"]}`); err != nil {
		t.Fatalf("at-all message should pass: %v", err)
	}
	for _, content := range []string{
		`{"atUserList":["u_local_b"]}`, // 缺正文
		`{"text":"   "}`,               // 正文为空
		`@Local B`,                     // 纯文本冒充结构化 @
	} {
		if err := v(constant.AtText, content); err == nil {
			t.Fatalf("invalid at message %s should fail", content)
		}
	}
}

func TestValidateTooLarge(t *testing.T) {
	big := strings.Repeat("a", MaxContentBytes+1)
	if err := v(constant.Text, big); err == nil {
		t.Fatal("oversized text should fail")
	}
}

// 通话记录由服务端生成，内容必须带 callID/callType/status，
// 否则客户端无法渲染出"已接通/已取消/未接听"这类语义。
func TestValidateCallRecord(t *testing.T) {
	valid := `{"callID":"c1","callType":"audio","status":"completed","initiatorID":"a","receiverID":"b","duration":12}`
	for _, ct := range []int32{constant.VoiceCall, constant.VideoCall} {
		if err := v(ct, valid); err != nil {
			t.Fatalf("contentType %d valid call record should pass: %v", ct, err)
		}
		if !IsCallRecord(ct) {
			t.Fatalf("IsCallRecord(%d) = false", ct)
		}
	}
	for _, content := range []string{
		`{"callType":"audio","status":"completed"}`, // 缺 callID
		`{"callID":"c1","status":"completed"}`,      // 缺 callType
		`{"callID":"c1","callType":"audio"}`,        // 缺 status
		`completed`,                                 // 纯文本冒充结构化消息
	} {
		if err := v(constant.VoiceCall, content); err == nil {
			t.Fatalf("invalid call record %s should fail", content)
		}
	}
	if IsCallRecord(constant.Text) || IsCallRecord(constant.Custom) {
		t.Fatal("ordinary content types must not be treated as call records")
	}
}
