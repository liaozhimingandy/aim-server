package config

import (
	"strings"
	"testing"
)

// TestValidateLiveKitClientURL 覆盖现场事故形态：RTC_LIVEKITURL 配成 http://<内网IP>:<端口>
// 时服务端仍然签发 Token，客户端拿到后只能连接失败/超时，现场只看到“发起通话提示超时”。
func TestValidateLiveKitClientURL(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		wantErr string
	}{
		{"生产 wss 域名", "wss://rtc.aim.alsoapp.com", ""},
		{"局域网 ws", "ws://192.168.0.105:7880", ""},
		{"带路径的 wss", "wss://rtc.aim.alsoapp.com/livekit", ""},
		{"事故地址 http 内网端口", "http://192.168.0.5:10005", "only connect over ws:// or wss://"},
		{"事故地址 https", "https://192.168.0.5:10005", "only connect over ws:// or wss://"},
		{"缺 scheme", "rtc.aim.alsoapp.com", "missing a scheme"},
		{"缺 host", "wss://", "has no host"},
		{"空值由上层处理", "", "missing a scheme"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLiveKitClientURL(tc.url)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("期望通过，实际报错: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("期望报错包含 %q，实际通过", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("期望报错包含 %q，实际为 %v", tc.wantErr, err)
			}
		})
	}
}

// TestRTCValidateSecurityRejectsHTTPURL 确认 RTC 启用时启动阶段就会拒绝非 ws/wss 地址。
func TestRTCValidateSecurityRejectsHTTPURL(t *testing.T) {
	r := &RTC{
		Enable:            true,
		LiveKitURL:        "http://192.168.0.5:10005",
		LiveKitAPIKey:     "devkey",
		LiveKitAPISecret:  "secret",
		TokenTTLSeconds:   600,
	}
	if err := r.ValidateSecurity(); err == nil {
		t.Fatal("http 形式的 livekitURL 必须在启动阶段被拒绝")
	}
	r.LiveKitURL = "wss://rtc.aim.alsoapp.com"
	if err := r.ValidateSecurity(); err != nil {
		t.Fatalf("合法 wss 地址不应报错: %v", err)
	}
}