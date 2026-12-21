package cachekey

import "time"

// 会话撤销标记：设备被撤销 / 会话被登出后，Access Token 在过期前仍然语法有效，
// 需要一张 Redis 黑名单让 ParseToken 立刻拒绝它。
// key 只带 session_id（随机会话 ID），不携带任何用户身份信息。
const revokedSessionPrefix = "AIM_SESSION_REVOKED:"

func GetRevokedSessionKey(sessionID string) string {
	return revokedSessionPrefix + sessionID
}

// RevokedSessionTTL 与 Access Token 最长有效期对齐：Token 过期后黑名单即可回收。
func RevokedSessionTTL(accessTTL time.Duration) time.Duration {
	if accessTTL <= 0 {
		return 2 * time.Hour
	}
	return accessTTL + time.Minute
}
