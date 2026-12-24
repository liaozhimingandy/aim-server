package rtc

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aim/aim-server/pkg/common/config"
)

func TestParticipantIdentityStableAndSanitized(t *testing.T) {
	cases := []struct {
		userID, deviceID, want string
	}{
		{"probe_a", "dev-a", "probe_a_dev-a"},
		{"probe a", "dev:a", "probe_a_dev_a"},
		{"user/x", "", "user_x_"},
	}
	for _, c := range cases {
		if got := participantIdentity(c.userID, c.deviceID); got != c.want {
			t.Fatalf("participantIdentity(%q,%q)=%q want %q", c.userID, c.deviceID, got, c.want)
		}
	}
	// 同一用户同一设备每次生成的 identity 必须一致，重连才能保持身份稳定。
	if participantIdentity("probe_a", "dev-a") != participantIdentity("probe_a", "dev-a") {
		t.Fatal("identity not stable across calls")
	}
	// 同一用户不同设备必须是不同参与者。
	if participantIdentity("probe_a", "dev-a") == participantIdentity("probe_a", "dev-b") {
		t.Fatal("different devices must not share identity")
	}
}

func TestSignLiveKitTokenClaimsAndSignature(t *testing.T) {
	svc := &Service{cfg: config.RTC{Enable: true, LiveKitURL: "ws://127.0.0.1:7880", LiveKitAPIKey: "devkey", LiveKitAPISecret: "test-secret", TokenTTLSeconds: 600}}
	now := time.Now()
	token, err := svc.signLiveKitToken("aim-abc123", "probe_a_dev-a", now, 600*time.Second)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt must have 3 parts, got %d", len(parts))
	}
	// 服务端签发的 token 必须能用同一 secret 校验通过。
	expect := hmac.New(sha256.New, []byte(svc.cfg.LiveKitAPISecret))
	expect.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(expect.Sum(nil)) != parts[2] {
		t.Fatal("signature mismatch")
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims struct {
		Iss   string `json:"iss"`
		Sub   string `json:"sub"`
		Exp   int64  `json:"exp"`
		Video struct {
			Room     string `json:"room"`
			RoomJoin bool   `json:"roomJoin"`
		} `json:"video"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Iss != svc.cfg.LiveKitAPIKey {
		t.Fatalf("iss=%q want %q", claims.Iss, svc.cfg.LiveKitAPIKey)
	}
	if claims.Sub != "probe_a_dev-a" {
		t.Fatalf("sub=%q", claims.Sub)
	}
	// room 必须绑定本次通话，客户端不能自选 room。
	if claims.Video.Room != "aim-abc123" || !claims.Video.RoomJoin {
		t.Fatalf("video claim=%+v", claims.Video)
	}
	// token 有效期必须与配置的 TTL 一致。
	if want := now.Add(600 * time.Second).Unix(); claims.Exp != want {
		t.Fatalf("exp=%d want %d", claims.Exp, want)
	}
}

func TestSignLiveKitTokenRequiresSecret(t *testing.T) {
	svc := &Service{cfg: config.RTC{LiveKitAPIKey: "devkey"}}
	if _, err := svc.signLiveKitToken("aim-x", "id", time.Now(), time.Minute); err == nil {
		t.Fatal("empty secret must not produce a token")
	}
}

func TestNewCallIDUniqueShape(t *testing.T) {
	seen := make(map[string]struct{}, 1000)
	for i := 0; i < 1000; i++ {
		id, err := newCallID()
		if err != nil {
			t.Fatalf("newCallID: %v", err)
		}
		// AIM ID Standard 1.0：call_id 统一 UUIDv7（32 位小写十六进制、第 13 位固定为版本号 7）。
		if len(id) != 32 {
			t.Fatalf("call id %q length=%d want 32", id, len(id))
		}
		if id[12] != '7' {
			t.Fatalf("call id %q is not UUIDv7", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate call id %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestCallIsActive(t *testing.T) {
	for _, st := range []CallState{StateInitiating, StateRinging, StateConnected} {
		if !(&Call{State: st}).IsActive() {
			t.Fatalf("state %d should be active", st)
		}
	}
	for _, st := range []CallState{StateEnded, StateRejected, StateCancelled, StateFailed} {
		if (&Call{State: st}).IsActive() {
			t.Fatalf("state %d should not be active", st)
		}
	}
}
