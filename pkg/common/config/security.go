package config

import (
	"fmt"
	"net/url"
	"strings"
)

// ValidateLiveKitClientURL 校验客户端连接 LiveKit 使用的地址。
func ValidateLiveKitClientURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("aim-rtc.yml: livekitURL %q is missing a scheme; only connect over ws:// or wss:// (set RTC_LIVEKITURL)", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("aim-rtc.yml: livekitURL %q has no host; only connect over ws:// or wss:// (set RTC_LIVEKITURL)", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "ws", "wss":
		return nil
	default:
		return fmt.Errorf("aim-rtc.yml: livekitURL %q is invalid; only connect over ws:// or wss:// (set RTC_LIVEKITURL)", raw)
	}
}
