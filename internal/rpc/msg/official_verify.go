package msg

import (
	"context"
	"strings"
	"sync"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
)

// officialIMUserResolver 判定某个 user_id 是否是「官方账号的消息传输身份」。
//
// 背景：官方账号与普通用户之间不存在好友关系，但双方必须能互发单聊消息：
//   - 用户 → 官方账号：允许（等价于「给官方账号发私信」）；
//   - 官方账号 → 用户：只允许服务端代发（MsgFrom=SysMsgType），客户端无法伪造。
//
// 这里只读取 im_official_account.im_user_id，并用 60 秒本地缓存避免每条消息打一次库；
// 账号被禁用/归档后缓存最多滞后 60 秒，且发送侧仍会在 API 层再校验一次运营状态。
type officialIMUserResolver struct {
	db    *pg.DB
	mu    sync.RWMutex
	cache map[string]officialIMUserEntry
	ttl   time.Duration
}

type officialIMUserEntry struct {
	official   bool
	expiresAt  time.Time
}

func newOfficialIMUserResolver(db *pg.DB) *officialIMUserResolver {
	return &officialIMUserResolver{
		db:    db,
		cache: make(map[string]officialIMUserEntry, 32),
		ttl:   60 * time.Second,
	}
}

func (r *officialIMUserResolver) lookup(ctx context.Context, userID string) bool {
	if r == nil || r.db == nil {
		return false
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	r.mu.RLock()
	if e, ok := r.cache[userID]; ok && e.expiresAt.After(time.Now()) {
		r.mu.RUnlock()
		return e.official
	}
	r.mu.RUnlock()

	var exists bool
	err := r.db.Pool.QueryRow(ctx,
		`select exists(select 1 from im_official_account where im_user_id = $1)`, userID).Scan(&exists)
	if err != nil {
		// 查询失败按「不是官方账号」处理：宁可走原有好友校验，也不放宽权限。
		return false
	}
	r.mu.Lock()
	r.cache[userID] = officialIMUserEntry{official: exists, expiresAt: time.Now().Add(r.ttl)}
	r.mu.Unlock()
	return exists
}

// IsOfficialIMUser 供消息校验使用。
func (r *officialIMUserResolver) IsOfficialIMUser(ctx context.Context, userID string) bool {
	return r.lookup(ctx, userID)
}

// invalidate 在账号绑定/解绑传输身份后调用（同进程内立即生效）。
func (r *officialIMUserResolver) invalidate(userID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.cache, strings.TrimSpace(userID))
	r.mu.Unlock()
}