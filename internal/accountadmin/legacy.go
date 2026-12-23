package accountadmin

import (
	"context"
	"errors"

	"aim/aim-server/pkg/common/storage/cache/cachekey"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/redis/go-redis/v9"
)

// RedisLegacyTokenRevoker 撤销旧 Token 白名单（UID_PID_TOKEN_STATUS:{userID}:{platform}）中的全部令牌。
// 只把 flag 改成 KickedToken，不删除哈希键，保持原有 TTL 与 token 状态语义。
type RedisLegacyTokenRevoker struct {
	rdb redis.UniversalClient
}

func NewRedisLegacyTokenRevoker(rdb redis.UniversalClient) *RedisLegacyTokenRevoker {
	return &RedisLegacyTokenRevoker{rdb: rdb}
}

func (r *RedisLegacyTokenRevoker) RevokeAllUserTokens(ctx context.Context, userID string) error {
	if r == nil || r.rdb == nil {
		return nil
	}
	var errsOut []error
	for platformID := 1; platformID <= int(constant.AdminPlatformID); platformID++ {
		if platformID == int(constant.AdminPlatformID) {
			// 管理员平台不用于普通用户 Token；保持跳过，避免误伤运维 Token。
			continue
		}
		key := cachekey.GetTokenKey(userID, platformID)
		m, err := r.rdb.HGetAll(ctx, key).Result()
		if err != nil {
			errsOut = append(errsOut, err)
			continue
		}
		if len(m) == 0 {
			continue
		}
		values := make(map[string]any, len(m))
		for token := range m {
			values[token] = constant.KickedToken
		}
		if err := r.rdb.HSet(ctx, key, values).Err(); err != nil {
			errsOut = append(errsOut, err)
		}
	}
	return errors.Join(errsOut...)
}
