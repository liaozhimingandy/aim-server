package config

import "github.com/spf13/viper"

// pushEnvBindings 显式列出 aim-push.yml 中支持环境变量覆盖的键。
// 部署入口使用不带 AIMENV_ 前缀的 PUSH_* 变量；未显式绑定的键继续沿用
// LoadConfig 的默认前缀（AIMENV_AIM_PUSH_*）与 yml 中的值。
var pushEnvBindings = []struct {
	key string
	env string
}{
	{"enable", "PUSH_ENABLE"},
	{"geTui.pushUrl", "PUSH_GETUI_PUSHURL"},
	{"geTui.appKey", "PUSH_GETUI_APPKEY"},
	{"geTui.masterSecret", "PUSH_GETUI_MASTERSECRET"},
	{"geTui.intent", "PUSH_GETUI_INTENT"},
	{"geTui.channelID", "PUSH_GETUI_CHANNELID"},
	{"geTui.channelName", "PUSH_GETUI_CHANNELNAME"},
	{"jpush.appKey", "PUSH_JPUSH_APPKEY"},
	{"jpush.masterSecret", "PUSH_JPUSH_MASTERSECRET"},
	{"jpush.pushURL", "PUSH_JPUSH_PUSHURL"},
	{"jpush.pushIntent", "PUSH_JPUSH_PUSHINTENT"},
	{"fcm.filePath", "PUSH_FCM_FILEPATH"},
	{"fcm.authURL", "PUSH_FCM_AUTHURL"},
	{"iosPush.pushSound", "PUSH_IOS_PUSHSOUND"},
	{"iosPush.badgeCount", "PUSH_IOS_BADGECOUNT"},
	{"iosPush.production", "PUSH_IOS_PRODUCTION"},
}

// BindEnv 实现 LoadConfig 的 EnvBinder 接口，把离线推送配置键绑定到 PUSH_* 环境变量。
func (p *Push) BindEnv(v *viper.Viper) {
	for _, binding := range pushEnvBindings {
		_ = v.BindEnv(binding.key, binding.env)
	}
}
