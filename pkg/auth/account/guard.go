package account

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"aim/aim-server/pkg/common/storage/cache/cachekey"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/redis/go-redis/v9"
)

// CacheEntry 是 Redis 中的最小状态快照（不包含封禁原因等后台敏感信息）。
type CacheEntry struct {
	Status int16      `json:"status"`
	Until  *time.Time `json:"until,omitempty"`
}

const (
	normalCacheTTL   = 30 * time.Second
	disabledCacheTTL = time.Hour
)

// StatusReader 是账号状态的持久化读取接口（由 pg.AccountStore 实现）。
type StatusReader interface {
	GetAccountStatus(ctx context.Context, userID string) (*model.UserAccount, error)
}

// Guard 是统一账号状态守卫。
//
// 判定顺序：
//  1. Redis 缓存命中：normal 直接放行；disabled/deleted 且未到期拒绝；临时封禁已到期放行；
//  2. 缓存缺失或 Redis 异常：回源 PostgreSQL；
//  3. 数据库异常或用户不存在：fail closed，返回 ErrGuardUnavailable / DisabledError。
//
// 禁用/恢复操作必须调用 Invalidate 主动刷新缓存，避免最长 30s 的 normal 缓存延迟。
type Guard struct {
	store StatusReader
	rdb   redis.UniversalClient
	now   func() time.Time
}

func NewGuard(store StatusReader, rdb redis.UniversalClient) *Guard {
	return &Guard{store: store, rdb: rdb, now: time.Now}
}

// SetClock 仅用于测试注入。
func (g *Guard) SetClock(f func() time.Time) {
	if f != nil {
		g.now = f
	}
}

// Check 校验账号当前是否允许使用 AIM。nil 表示允许。
func (g *Guard) Check(ctx context.Context, userID string) error {
	if g == nil || g.store == nil {
		return ErrGuardUnavailable
	}
	if userID == "" {
		return ErrGuardUnavailable
	}
	now := g.now()
	if g.rdb != nil {
		raw, err := g.rdb.Get(ctx, cachekey.GetAccountGuardKey(userID)).Bytes()
		if err == nil {
			var entry CacheEntry
			if json.Unmarshal(raw, &entry) == nil {
				return evaluate(userID, entry.Status, entry.Until, now)
			}
		}
		// redis.Nil 或 Redis 异常都回源 DB，数据库是最终权威。
	}
	acc, err := g.store.GetAccountStatus(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrAccountNotFound) {
			return &DisabledError{UserID: userID, Status: model.AccountStatusDeleted}
		}
		return ErrGuardUnavailable
	}
	entry := CacheEntry{Status: acc.Status, Until: acc.DisabledUntil}
	g.writeCache(ctx, userID, entry, now)
	return evaluate(userID, entry.Status, entry.Until, now)
}

// Invalidate 在管理员禁用/恢复/到期后刷新缓存。
// acc 为 nil 表示删除缓存（恢复后下次请求回源 DB 确认 normal）。
func (g *Guard) Invalidate(ctx context.Context, userID string, acc *model.UserAccount) error {
	if g == nil || g.rdb == nil {
		return nil
	}
	if acc == nil {
		return g.rdb.Del(ctx, cachekey.GetAccountGuardKey(userID)).Err()
	}
	entry := CacheEntry{Status: acc.Status, Until: acc.DisabledUntil}
	ttl := cacheTTL(acc.Status, acc.DisabledUntil, g.now())
	if ttl <= 0 {
		return g.rdb.Del(ctx, cachekey.GetAccountGuardKey(userID)).Err()
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return g.rdb.Set(ctx, cachekey.GetAccountGuardKey(userID), raw, ttl).Err()
}

func (g *Guard) writeCache(ctx context.Context, userID string, entry CacheEntry, now time.Time) {
	if g.rdb == nil {
		return
	}
	ttl := cacheTTL(entry.Status, entry.Until, now)
	if ttl <= 0 {
		return
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	// 缓存写入失败不影响安全判定（本次已由 DB 判定），忽略错误。
	_ = g.rdb.Set(ctx, cachekey.GetAccountGuardKey(userID), raw, ttl).Err()
}

func evaluate(userID string, status int16, until *time.Time, now time.Time) error {
	switch status {
	case model.AccountStatusNormal:
		return nil
	case model.AccountStatusDisabled:
		if until != nil && !until.After(now) {
			// 临时封禁已到期：按 normal 处理，持久化状态由定时任务收敛。
			return nil
		}
		return &DisabledError{UserID: userID, Status: status, Until: until}
	case model.AccountStatusDeleted:
		return &DisabledError{UserID: userID, Status: status}
	default:
		// 未知状态必须 fail closed。
		return ErrGuardUnavailable
	}
}

func cacheTTL(status int16, until *time.Time, now time.Time) time.Duration {
	if status == model.AccountStatusNormal {
		return normalCacheTTL
	}
	if status == model.AccountStatusDisabled && until != nil {
		remain := until.Sub(now)
		if remain <= 0 {
			return 0
		}
		if remain > disabledCacheTTL {
			return disabledCacheTTL
		}
		return remain + time.Second
	}
	return disabledCacheTTL
}
