// 用户公开用户名（user_name）相关 HTTP 接口。
//
// 设计要点：
//   - user_id 一律来自 Token（mcontext.GetOpUserID），不接受客户端传入他人身份；
//   - 用户名只用于展示与精确搜索，不是认证凭证、不是权限凭证；
//   - 检查/搜索接口限流，防止批量枚举用户名；
//   - 搜索结果只返回公开字段（user_id / nickname / face_url / user_name / ex），
//     不含 account_id、手机号、邮箱。
package api

import (
	"sync"
	"time"

	"github.com/aim-im/aim-protocol/user"
	"github.com/aim-im/aim-tools/a2r"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

// userNameLookupLimiter 是"用户名检查/搜索"的限流器（每调用者 60 秒内最多 20 次）。
//
// 说明：当前实现是进程内令牌桶，适用于单实例 API。
// 若 API 扩容为多实例，需要换成 Redis 计数器（缓存键规范见 AIM_DATABASE_FINAL_STANDARD.md
// §Redis），否则限流额度会按实例数放大。这一点已在报告"未完成事项"中标注。
type userNameLookupLimiter struct {
	mu     sync.Mutex
	window time.Duration
	limit  int
	hits   map[string][]time.Time
}

var userLookupLimiter = &userNameLookupLimiter{
	window: time.Minute,
	limit:  20,
	hits:   make(map[string][]time.Time),
}

// allow 返回本次请求是否放行，并清理过期窗口。
func (l *userNameLookupLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.hits[key]
	kept := list[:0]
	for _, t := range list {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

func (l *userNameLookupLimiter) check(c *gin.Context) bool {
	key := mcontext.GetOpUserID(c)
	if key == "" {
		key = "ip:" + c.ClientIP()
	}
	if !l.allow(key) {
		apiresp.GinError(c, errs.ErrLimitExceeded.WrapMsg("用户名查询过于频繁，请稍后再试"))
		return false
	}
	return true
}

// GetMyUserName 获取当前登录用户的用户名（GET /user/user_name）。
func (u *UserApi) GetMyUserName(c *gin.Context) {
	resp, err := u.Client.GetUserName(c, &user.GetUserNameReq{UserID: mcontext.GetOpUserID(c)})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

type setUserNameReq struct {
	UserName string `json:"user_name" binding:"max=64"`
}

// SetUserName 设置/修改当前登录用户的用户名（POST /user/set_user_name）。
// user_name 传空串表示清除用户名（释放该用户名，其它用户可再次使用）。
func (u *UserApi) SetUserName(c *gin.Context) {
	req, err := a2r.ParseRequest[setUserNameReq](c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := u.Client.SetUserName(c, &user.SetUserNameReq{
		UserID:   mcontext.GetOpUserID(c),
		UserName: req.UserName,
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// CheckUserName 用户名可用性检查（GET /user/check_user_name?user_name=xxx）。
func (u *UserApi) CheckUserName(c *gin.Context) {
	if !userLookupLimiter.check(c) {
		return
	}
	resp, err := u.Client.CheckUserNameAvailable(c, &user.CheckUserNameReq{UserName: c.Query("user_name")})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// SearchByUserName 按用户名精确搜索用户（GET /user/search_by_user_name?user_name=xxx）。
func (u *UserApi) SearchByUserName(c *gin.Context) {
	if !userLookupLimiter.check(c) {
		return
	}
	resp, err := u.Client.GetUserByUserName(c, &user.GetUserByUserNameReq{UserName: c.Query("user_name")})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}
