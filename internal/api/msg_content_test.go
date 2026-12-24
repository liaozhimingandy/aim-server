package api

import (
	"net/http/httptest"
	"testing"

	"aim/aim-server/pkg/apistruct"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/gin-gonic/gin"
)

func testContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/msg/send_msg", nil)
	return c
}

// 文本消息经 HTTP API 写入时必须保持原文，不能包成 {"content":"..."}，
// 否则与网关链路的存储形状不一致，各端只能各自猜测。
func TestNewUserSendMsgReqKeepsPlainText(t *testing.T) {
	api := &MessageApi{}
	for name, content := range map[string]any{
		"text elem":  map[string]any{"content": "你好"},
		"bare text":  "你好",
		"text field": map[string]any{"text": "你好"},
	} {
		req := api.newUserSendMsgReq(nil, &apistruct.SendMsg{
			SendID:      "u_local_a",
			ContentType: constant.Text,
			Content:     content,
		})
		if got := string(req.MsgData.Content); got != "你好" {
			t.Fatalf("%s: text content = %q, want %q", name, got, "你好")
		}
		if req.MsgData.ContentType != constant.Text {
			t.Fatalf("%s: content type = %d", name, req.MsgData.ContentType)
		}
		if req.MsgData.MsgFrom != constant.UserMsgType {
			t.Fatalf("%s: msg from = %d, want user message", name, req.MsgData.MsgFrom)
		}
	}
}

// 结构化消息（图片/语音/自定义等）仍然保存 JSON 负载，键名保持调用方给的原样。
func TestNewUserSendMsgReqKeepsStructuredPayload(t *testing.T) {
	api := &MessageApi{}
	req := api.newUserSendMsgReq(nil, &apistruct.SendMsg{
		SendID:      "u_local_a",
		ContentType: constant.Picture,
		Content: map[string]any{
			"url":           "https://cdn.example.com/a.png",
			"fileName":      "a.png",
			"sourcePicture": map[string]any{"url": "https://cdn.example.com/a.png"},
		},
	})
	want := `{"fileName":"a.png","sourcePicture":{"url":"https://cdn.example.com/a.png"},"url":"https://cdn.example.com/a.png"}`
	if got := string(req.MsgData.Content); got != want {
		t.Fatalf("picture content = %q, want %q", got, want)
	}
}

// 调用方显式带 clientMsgID 时透传，便于 HTTP 侧重试幂等；未带才由服务端生成。
func TestNewUserSendMsgReqHonoursClientMsgID(t *testing.T) {
	api := &MessageApi{}
	req := api.newUserSendMsgReq(nil, &apistruct.SendMsg{
		SendID:      "u_local_a",
		ContentType: constant.Text,
		ClientMsgID: "client-abc",
		Content:     "hi",
	})
	if req.MsgData.ClientMsgID != "client-abc" {
		t.Fatalf("client msg id = %q", req.MsgData.ClientMsgID)
	}

	generated := api.newUserSendMsgReq(nil, &apistruct.SendMsg{
		SendID:      "u_local_a",
		ContentType: constant.Text,
		Content:     "hi",
	})
	if generated.MsgData.ClientMsgID == "" {
		t.Fatal("server must generate a client msg id when omitted")
	}
}

func TestTextElemContentFallbacks(t *testing.T) {
	cases := []struct {
		name    string
		content any
		want    string
	}{
		{"bare string", "hello", "hello"},
		{"standard", map[string]any{"content": "hello"}, "hello"},
		{"text key", map[string]any{"text": "hello"}, "hello"},
		{"empty", map[string]any{}, ""},
		{"non string", map[string]any{"content": 12}, ""},
		{"nil", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := textElemContent(c.content); got != c.want {
				t.Fatalf("textElemContent() = %q, want %q", got, c.want)
			}
		})
	}
}

// HTTP 入口必须接受文档里列出的全部类型（名片、位置、合并、引用等），
// 且内容校验与网关链路共用同一套规则，而不是靠 apistruct 结构体字段的宽严。
func TestGetSendMsgReqAcceptsDocumentedTypes(t *testing.T) {
	api := &MessageApi{}
	c := testContext()
	cases := []struct {
		name        string
		contentType int32
		content     any
	}{
		{"text", constant.Text, "纯文本"},
		{"picture flat", constant.Picture, map[string]any{"url": "https://cdn/a.png"}},
		{"voice", constant.Voice, map[string]any{"url": "https://cdn/a.mp3", "duration": 3200}},
		{"video", constant.Video, map[string]any{"videoUrl": "https://cdn/a.mp4"}},
		{"file", constant.File, map[string]any{"url": "https://cdn/a.pdf", "fileName": "a.pdf"}},
		{"at text", constant.AtText, map[string]any{"text": "@Local B 看这里", "atUserList": []any{"u_local_b"}}},
		{"card", constant.Card, map[string]any{"userID": "u_local_b", "nickname": "Local B"}},
		{"location", constant.Location, map[string]any{"latitude": 22.5431, "longitude": 114.0579, "description": "深圳"}},
		{"custom", constant.Custom, map[string]any{"customType": "sticker", "data": map[string]any{"id": "1"}}},
		{"merger", constant.Merger, map[string]any{"title": "聊天记录", "msgList": []any{}}},
		{"quote", constant.Quote, map[string]any{"text": "同意", "quoteMessage": map[string]any{"serverMsgID": "1"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := api.getSendMsgReq(c, apistruct.SendMsg{
				SendID:      "u_local_a",
				ContentType: tc.contentType,
				Content:     tc.content,
			})
			if err != nil {
				t.Fatalf("contentType %d rejected: %v", tc.contentType, err)
			}
			if len(req.MsgData.Content) == 0 {
				t.Fatalf("contentType %d stored empty content", tc.contentType)
			}
		})
	}
}

func TestGetSendMsgReqRejectsMismatchedContent(t *testing.T) {
	api := &MessageApi{}
	c := testContext()
	cases := []struct {
		name        string
		contentType int32
		content     any
	}{
		{"empty text", constant.Text, ""},
		{"text as picture", constant.Picture, "hello"},
		{"picture without url", constant.Picture, map[string]any{"fileName": "a.png"}},
		{"location missing longitude", constant.Location, map[string]any{"latitude": 22.5}},
		{"at text without body", constant.AtText, map[string]any{"atUserList": []any{"u_local_b"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := api.getSendMsgReq(c, apistruct.SendMsg{
				SendID:      "u_local_a",
				ContentType: tc.contentType,
				Content:     tc.content,
			}); err == nil {
				t.Fatalf("contentType %d accepted invalid content %v", tc.contentType, tc.content)
			}
		})
	}
}
