package cachekey

// 账号状态守卫缓存：值为 JSON 状态快照。禁用时主动覆盖，恢复时删除；
// 缓存只用于减少热路径 DB 查询，最终判定以 PostgreSQL 为准，缓存缺失/异常都会回源 DB。
const accountGuardPrefix = "AIM_ACCOUNT_GUARD:"

func GetAccountGuardKey(userID string) string {
	return accountGuardPrefix + userID
}
