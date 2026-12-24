package cachekey

import (
	"strings"
	"time"
)

var (
	// OnlineKey 在线用户 key（带 aim:{env}: 命名空间前缀）。
	OnlineKey = Prefix + "ONLINE:"
	// OnlineChannel 是 Redis Pub/Sub 频道名而不是 key，不加命名空间前缀。
	OnlineChannel = "online_change"
)

// OnlineExpire 是在线状态的过期时长。它是常量不是 key：
// 调用方需要在常量表达式里做除法（如 OnlineExpire/3），因此不能跟随前缀改成变量。
const OnlineExpire = time.Hour / 2

func GetOnlineKey(userID string) string {
	return OnlineKey + userID
}

func GetOnlineKeyUserID(key string) string {
	return strings.TrimPrefix(key, OnlineKey)
}
