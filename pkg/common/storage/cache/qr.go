package cache

import "context"

// InviteTokenCache 缓存个人好友邀请的明文 Token。
// PostgreSQL 只存摘要，缓存用于复用个人邀请时返回二维码内容；缓存缺失时业务会轮换新 Token。
type InviteTokenCache interface {
	GetFriendToken(ctx context.Context, creatorUserID string) (inviteID int64, token string, ok bool, err error)
	SetFriendToken(ctx context.Context, creatorUserID string, inviteID int64, token string) error
	DeleteFriendToken(ctx context.Context, creatorUserID string) error
}
