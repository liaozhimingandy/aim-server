package cmd

import "testing"

// RTC 配置必须读取 RTC_* 环境变量前缀，而不是 AIMENV_AIM_RTC_*。
func TestRTCCfgEnvPrefix(t *testing.T) {
	if got := ConfigEnvPrefixMap[AimRTCCfgFileName]; got != "RTC" {
		t.Fatalf("aim-rtc.yml env prefix = %q, want RTC", got)
	}
}
