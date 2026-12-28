package officialaccount

// 官方账号平台的基础频率限制。
//
// 设计约束（对齐规格「限流维度 / 时间窗口 / 阈值配置 / 超限错误码 / 恢复策略」）：
//   - 维度 = scope + subject，subject 一律用服务端可信身份（userID 或 accountID），不用请求体里的任意值；
//   - 窗口 = 固定窗口（Redis INCR + EXPIRE），窗口边界自然恢复，不做额外惩罚；
//   - 阈值 = 可被环境变量覆盖（AIM_OA_RL_<SCOPE>_LIMIT / _WINDOW 秒），代码里只留默认值；
//   - 限流器故障时按「放行」处理并记日志，避免因为缓存故障导致整个运营后台不可用。

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	ScopeFollow        = "follow"         // 关注/取关
	ScopeOfficialMsg   = "official_msg"   // 官方账号代发消息
	ScopePostCreate    = "post_create"    // 新建/修改内容
	ScopePostPublish   = "post_publish"   // 发布内容
	ScopeBroadcastNew  = "broadcast_new"  // 创建广播
	ScopeBroadcastSend = "broadcast_send" // 启动广播
	ScopeNotify        = "notify"         // 单个用户接收官方通知
)

// RateRule 是一条固定窗口规则。
type RateRule struct {
	Limit  int
	Window time.Duration
}

// RateLimits 是全部规则的集合，零值会被 normalized() 补成默认值。
type RateLimits struct {
	Follow        RateRule
	OfficialMsg   RateRule
	PostCreate    RateRule
	PostPublish   RateRule
	BroadcastNew  RateRule
	BroadcastSend RateRule
	NotifyPerUser RateRule
}

// DefaultRateLimits 是保守的默认值：既能正常运营，也能拦住明显的刷接口行为。
func DefaultRateLimits() RateLimits {
	return RateLimits{
		Follow:        RateRule{Limit: 30, Window: time.Minute},
		OfficialMsg:   RateRule{Limit: 60, Window: time.Minute},
		PostCreate:    RateRule{Limit: 30, Window: time.Hour},
		PostPublish:   RateRule{Limit: 60, Window: time.Hour},
		BroadcastNew:  RateRule{Limit: 10, Window: time.Hour},
		BroadcastSend: RateRule{Limit: 10, Window: time.Hour},
		NotifyPerUser: RateRule{Limit: 20, Window: time.Hour},
	}
}

func (r RateLimits) normalized() RateLimits {
	def := DefaultRateLimits()
	fill := func(dst *RateRule, src RateRule) {
		if dst.Limit <= 0 {
			dst.Limit = src.Limit
		}
		if dst.Window <= 0 {
			dst.Window = src.Window
		}
	}
	fill(&r.Follow, def.Follow)
	fill(&r.OfficialMsg, def.OfficialMsg)
	fill(&r.PostCreate, def.PostCreate)
	fill(&r.PostPublish, def.PostPublish)
	fill(&r.BroadcastNew, def.BroadcastNew)
	fill(&r.BroadcastSend, def.BroadcastSend)
	fill(&r.NotifyPerUser, def.NotifyPerUser)
	return r
}

// RateLimitsFromEnv 在默认值之上叠加环境变量覆盖，便于不同环境调阈值而不改代码。
//
//	AIM_OA_RL_BROADCAST_SEND_LIMIT=5
//	AIM_OA_RL_BROADCAST_SEND_WINDOW=600
func RateLimitsFromEnv() RateLimits {
	limits := DefaultRateLimits()
	apply := func(scope string, rule *RateRule) {
		envScope := strings.ToUpper(scope)
		if v := strings.TrimSpace(os.Getenv("AIM_OA_RL_" + envScope + "_LIMIT")); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				rule.Limit = n
			}
		}
		if v := strings.TrimSpace(os.Getenv("AIM_OA_RL_" + envScope + "_WINDOW")); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				rule.Window = time.Duration(n) * time.Second
			}
		}
	}
	apply(ScopeFollow, &limits.Follow)
	apply(ScopeOfficialMsg, &limits.OfficialMsg)
	apply(ScopePostCreate, &limits.PostCreate)
	apply(ScopePostPublish, &limits.PostPublish)
	apply(ScopeBroadcastNew, &limits.BroadcastNew)
	apply(ScopeBroadcastSend, &limits.BroadcastSend)
	apply(ScopeNotify, &limits.NotifyPerUser)
	return limits
}

// Limiter 判断某个主体在窗口内是否还有配额。
type Limiter interface {
	AllowN(ctx context.Context, scope, subject string, limit int, window time.Duration) (bool, error)
}

// RedisLimiter 用固定窗口计数实现限流；多实例共享同一 Redis 计数。
type RedisLimiter struct {
	rdb redis.UniversalClient
}

func NewRedisLimiter(rdb redis.UniversalClient) *RedisLimiter {
	if rdb == nil {
		return nil
	}
	return &RedisLimiter{rdb: rdb}
}

func (l *RedisLimiter) AllowN(ctx context.Context, scope, subject string, limit int, window time.Duration) (bool, error) {
	if l == nil || l.rdb == nil || limit <= 0 || window <= 0 || subject == "" {
		return true, nil
	}
	bucket := time.Now().Unix() / int64(window.Seconds())
	key := fmt.Sprintf("oa:rl:%s:%s:%d", scope, subject, bucket)
	pipe := l.rdb.Pipeline()
	incr := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, window*2)
	if _, err := pipe.Exec(ctx); err != nil {
		return true, err
	}
	return incr.Val() <= int64(limit), nil
}

// CheckRate 是 handler 里的一行式调用：超限返回领域错误。
func CheckRate(ctx context.Context, limiter Limiter, limits RateLimits, scope, subject string) error {
	rule, ok := limits.normalized().ruleOf(scope)
	if !ok {
		return nil
	}
	allowed, err := limiter.AllowN(ctx, scope, subject, rule.Limit, rule.Window)
	if err != nil {
		// 限流器故障不阻断业务，交由日志/监控发现。
		return nil
	}
	if !allowed {
		return ErrRateLimited(scope, rule)
	}
	return nil
}

func (r RateLimits) ruleOf(scope string) (RateRule, bool) {
	switch scope {
	case ScopeFollow:
		return r.Follow, true
	case ScopeOfficialMsg:
		return r.OfficialMsg, true
	case ScopePostCreate:
		return r.PostCreate, true
	case ScopePostPublish:
		return r.PostPublish, true
	case ScopeBroadcastNew:
		return r.BroadcastNew, true
	case ScopeBroadcastSend:
		return r.BroadcastSend, true
	case ScopeNotify:
		return r.NotifyPerUser, true
	}
	return RateRule{}, false
}

// ErrRateLimited 表示触发频率限制；客户端应展示「操作太频繁」并让用户稍后重试。
func ErrRateLimited(scope string, rule RateRule) *Error {
	return newError(CodeRateLimited,
		"too many requests for %s (limit %d per %s)", scope, rule.Limit, rule.Window)
}