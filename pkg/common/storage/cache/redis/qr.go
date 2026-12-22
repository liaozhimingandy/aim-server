package redis

import (
	"context"
	"encoding/json"

	"aim/aim-server/pkg/common/storage/cache"
	"aim/aim-server/pkg/common/storage/cache/cachekey"
	"github.com/aim-im/aim-tools/errs"
	"github.com/redis/go-redis/v9"
)

type qrInviteTokenCache struct {
	rdb redis.UniversalClient
}

type qrFriendToken struct {
	InviteID int64  `json:"invite_id"`
	Token    string `json:"token"`
}

// NewQRInviteTokenCache 使用既有 Redis 实例缓存用户个人邀请的明文 Token，
// 支持多实例共享并在进程重启后继续复用同一二维码。
func NewQRInviteTokenCache(rdb redis.UniversalClient) cache.InviteTokenCache {
	return &qrInviteTokenCache{rdb: rdb}
}

func (c *qrInviteTokenCache) GetFriendToken(ctx context.Context, creatorUserID string) (int64, string, bool, error) {
	raw, err := c.rdb.Get(ctx, cachekey.GetQRFriendTokenKey(creatorUserID)).Bytes()
	if err != nil {
		if err == redis.Nil {
			return 0, "", false, nil
		}
		return 0, "", false, errs.Wrap(err)
	}
	var v qrFriendToken
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, "", false, errs.Wrap(err)
	}
	return v.InviteID, v.Token, true, nil
}

func (c *qrInviteTokenCache) SetFriendToken(ctx context.Context, creatorUserID string, inviteID int64, token string) error {
	raw, err := json.Marshal(qrFriendToken{InviteID: inviteID, Token: token})
	if err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(c.rdb.Set(ctx, cachekey.GetQRFriendTokenKey(creatorUserID), raw, 0).Err())
}

func (c *qrInviteTokenCache) DeleteFriendToken(ctx context.Context, creatorUserID string) error {
	return errs.Wrap(c.rdb.Del(ctx, cachekey.GetQRFriendTokenKey(creatorUserID)).Err())
}
