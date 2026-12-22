package qr

import (
	"context"
	"sync"

	"aim/aim-server/pkg/common/storage/cache"
)

type cachedFriendToken struct {
	inviteID int64
	token    string
}

// memoryInviteTokenCache 为测试或未注入外部缓存时提供进程内 Token 缓存。
type memoryInviteTokenCache struct {
	mu     sync.RWMutex
	tokens map[string]cachedFriendToken
}

func newMemoryInviteTokenCache() cache.InviteTokenCache {
	return &memoryInviteTokenCache{tokens: make(map[string]cachedFriendToken)}
}

func (c *memoryInviteTokenCache) GetFriendToken(_ context.Context, creatorUserID string) (int64, string, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.tokens[creatorUserID]
	if !ok {
		return 0, "", false, nil
	}
	return v.inviteID, v.token, true, nil
}

func (c *memoryInviteTokenCache) SetFriendToken(_ context.Context, creatorUserID string, inviteID int64, token string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[creatorUserID] = cachedFriendToken{inviteID: inviteID, token: token}
	return nil
}

func (c *memoryInviteTokenCache) DeleteFriendToken(_ context.Context, creatorUserID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, creatorUserID)
	return nil
}
