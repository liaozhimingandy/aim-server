package config

import "github.com/spf13/viper"

// BindEnv 把 aim-push.yml 的配置键绑定到 PUSH_* 环境变量。
// 环境变量优先级高于 yml 文件；空字符串按未设置处理。
func (p *Push) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "enable", "PUSH_ENABLE")
	bindEnvAliases(v, "geTui.pushUrl", "PUSH_GETUI_PUSHURL")
	bindEnvAliases(v, "geTui.appKey", "PUSH_GETUI_APPKEY")
	bindEnvAliases(v, "geTui.masterSecret", "PUSH_GETUI_MASTERSECRET")
	bindEnvAliases(v, "geTui.intent", "PUSH_GETUI_INTENT")
	bindEnvAliases(v, "geTui.channelID", "PUSH_GETUI_CHANNELID")
	bindEnvAliases(v, "geTui.channelName", "PUSH_GETUI_CHANNELNAME")
	bindEnvAliases(v, "jpush.appKey", "PUSH_JPUSH_APPKEY")
	bindEnvAliases(v, "jpush.masterSecret", "PUSH_JPUSH_MASTERSECRET")
	bindEnvAliases(v, "jpush.pushURL", "PUSH_JPUSH_PUSHURL")
	bindEnvAliases(v, "jpush.pushIntent", "PUSH_JPUSH_PUSHINTENT")
	bindEnvAliases(v, "fcm.filePath", "PUSH_FCM_FILEPATH")
	bindEnvAliases(v, "fcm.authURL", "PUSH_FCM_AUTHURL")
	bindEnvAliases(v, "iosPush.pushSound", "PUSH_IOS_PUSHSOUND")
	bindEnvAliases(v, "iosPush.badgeCount", "PUSH_IOS_BADGECOUNT")
	bindEnvAliases(v, "iosPush.production", "PUSH_IOS_PRODUCTION")
	bindEnvAliases(v, "fullUserCache", "PUSH_FULL_USER_CACHE")
}
