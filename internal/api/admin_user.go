package api

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"aim/aim-server/internal/accountadmin"
	"aim/aim-server/internal/rtc"
	"aim/aim-server/pkg/auth/account"
	"aim/aim-server/pkg/authverify"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/rpcli"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// AdminUserApi 提供管理员用户账号禁用、恢复、状态、封禁记录、会话与强制下线接口。
// 所有接口都要求管理员 Token（token 请求头），并额外通过 authverify.CheckAdmin 校验管理员白名单，
// 绝不信任客户端传入的 is_admin 等字段。
type AdminUserApi struct {
	svc        *accountadmin.Service
	imAdminIDs []string
}

func newAdminUserAPI(ctx context.Context, cfg *Config, client discovery.SvcDiscoveryRegistry, authn *AuthnApi, rtcSvc *rtc.Service) (*AdminUserApi, error) {
	var (
		pgdb   *pg.DB
		rdb    redis.UniversalClient
		guard  *account.Guard
		marker accountadmin.SessionRevocationMarker
	)
	if authn != nil {
		pgdb, rdb, guard = authn.pgdb, authn.rdb, authn.guard
		marker = authn.revocations
	} else {
		var err error
		pgdb, err = pg.OpenShared(ctx, cfg.Postgres)
		if err != nil {
			return nil, err
		}
		rdb, err = redisutil.NewRedisClient(ctx, cfg.Redis.Build())
		if err != nil {
			return nil, err
		}
		guard = account.NewGuard(pg.NewAccountStore(pgdb), rdb)
		marker = &redisRevocations{rdb: rdb}
	}
	accessTTL := time.Duration(cfg.API.Authn.TokenPolicy.AccessTokenMinutes) * time.Minute
	if accessTTL <= 0 {
		accessTTL = 2 * time.Hour
	}
	svc := accountadmin.New(accountadmin.Config{
		Store:          accountadmin.NewPGStore(pgdb),
		Guard:          guard,
		SessionMarker:  marker,
		LegacyTokens:   accountadmin.NewRedisLegacyTokenRevoker(rdb),
		Gateway:        accountadmin.NewDiscoveryGatewayKicker(client, cfg.Share.RpcRegisterName.MessageGateway),
		RTC:            rtcSvc,
		AdminIDs:       cfg.Share.IMAdminUserID,
		AccessTokenTTL: accessTTL,
	})
	return &AdminUserApi{svc: svc, imAdminIDs: cfg.Share.IMAdminUserID}, nil
}

// ginAdminAuth 为 GET/POST 管理员接口统一解析 token 头。
// 全局 GinParseToken 只拦截 POST，因此 GET 管理接口必须在该中间件补一次解析，避免未鉴权读取。
func ginAdminAuth(authClient *rpcli.AuthClient) gin.HandlerFunc {
	return func(c *gin.Context) {
		if mcontext.GetOpUserID(c) != "" {
			c.Next()
			return
		}
		// 全局 GinParseOperationID 只给 POST 注入 operationID；GET 管理接口调用 RPC 前必须补齐，
		// 否则 auth RPC 会因 ctx missing operationID 返回 1001。
		if mcontext.GetOperationID(c) == "" {
			operationID := strings.TrimSpace(c.GetHeader(constant.OperationID))
			if operationID == "" {
				operationID = strconv.FormatInt(time.Now().UnixNano(), 10)
			}
			c.Set(constant.OperationID, operationID)
		}
		token := c.GetHeader(constant.Token)
		if token == "" {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("header must have token"))
			c.Abort()
			return
		}
		resp, err := authClient.ParseToken(c, token)
		if err != nil {
			apiresp.GinError(c, err)
			c.Abort()
			return
		}
		c.Set(constant.OpUserPlatform, constant.PlatformIDToName(int(resp.PlatformID)))
		c.Set(constant.OpUserID, resp.UserID)
		c.Next()
	}
}

// ginRequireAdmin 强制要求调用者是 IMAdminUserID 里的管理员。
//
// 为什么要单独一个中间件：ginAdminAuth 只校验「token 有效」，不校验「是不是管理员」，
// 名字容易让人误以为已经做了权限判断。平台级运营指标（注册量/活跃用户/活跃群）
// 这类接口必须在 token 校验之后再叠一层管理员校验，否则任何登录用户（甚至匿名）都能拉。
func ginRequireAdmin(imAdminUserIDs []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := authverify.CheckAdmin(c, imAdminUserIDs); err != nil {
			apiresp.GinError(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

func (a *AdminUserApi) requireAdmin(c *gin.Context) (adminID string, ok bool) {
	if err := authverify.CheckAdmin(c, a.imAdminIDs); err != nil {
		apiresp.GinError(c, err)
		return "", false
	}
	adminID = mcontext.GetOpUserID(c)
	if adminID == "" {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("admin identity missing"))
		return "", false
	}
	return adminID, true
}

func adminRequestID(c *gin.Context, bodyRequestID string) string {
	if v := strings.TrimSpace(bodyRequestID); v != "" {
		return v
	}
	if v := strings.TrimSpace(c.GetHeader(constant.OperationID)); v != "" {
		return v
	}
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}

func adminError(c *gin.Context, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, accountadmin.ErrInvalidArgs):
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
	case errors.Is(err, accountadmin.ErrProtectedAccount):
		apiresp.GinError(c, servererrs.ErrAccountProtected.WrapMsg(err.Error()))
	case errors.Is(err, accountadmin.ErrAccountNotFound):
		apiresp.GinError(c, servererrs.ErrUserIDNotFound.WrapMsg(err.Error()))
	case errors.Is(err, accountadmin.ErrAccountDeleted):
		apiresp.GinError(c, servererrs.ErrAccountDeleted.WrapMsg(err.Error()))
	default:
		log.ZError(c, "admin user account operation failed", err)
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("admin account operation failed"))
	}
}

type adminDisableReq struct {
	Reason    string     `json:"reason"`
	BanType   string     `json:"ban_type"`
	ExpireAt  *time.Time `json:"expire_at"`
	RequestID string     `json:"request_id"`
}

// DisableUser POST /admin/users/{user_id}/disable
func (a *AdminUserApi) DisableUser(c *gin.Context) {
	adminID, ok := a.requireAdmin(c)
	if !ok {
		return
	}
	targetID := c.Param("user_id")
	var req adminDisableReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	res, err := a.svc.Disable(c, adminID, targetID, accountadmin.DisableRequest{
		Reason: req.Reason, BanType: req.BanType, ExpireAt: req.ExpireAt,
		RequestID: adminRequestID(c, req.RequestID),
	})
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, res)
}

type adminActionReq struct {
	Reason    string `json:"reason"`
	RequestID string `json:"request_id"`
}

// EnableUser POST /admin/users/{user_id}/enable
func (a *AdminUserApi) EnableUser(c *gin.Context) {
	adminID, ok := a.requireAdmin(c)
	if !ok {
		return
	}
	targetID := c.Param("user_id")
	var req adminActionReq
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	res, err := a.svc.Enable(c, adminID, targetID, req.Reason, adminRequestID(c, req.RequestID))
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, res)
}

// GetUserStatus GET /admin/users/{user_id}/status
func (a *AdminUserApi) GetUserStatus(c *gin.Context) {
	if _, ok := a.requireAdmin(c); !ok {
		return
	}
	res, err := a.svc.GetStatus(c, c.Param("user_id"))
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, res)
}

type adminBanRecordsResp struct {
	Total    int64                  `json:"total"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"page_size"`
	Items    []*model.UserBanRecord `json:"items"`
}

// GetBanRecords GET /admin/users/{user_id}/ban-records?page=1&page_size=20&status=active&order=desc
func (a *AdminUserApi) GetBanRecords(c *gin.Context) {
	if _, ok := a.requireAdmin(c); !ok {
		return
	}
	page, pageSize := adminPagination(c)
	status := strings.TrimSpace(c.Query("status"))
	if status != "" && status != model.BanStatusActive && status != model.BanStatusExpired &&
		status != model.BanStatusRevoked && status != model.BanStatusCompleted {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid status"))
		return
	}
	order := strings.ToLower(c.Query("order"))
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid order"))
		return
	}
	result, err := a.svc.ListBanRecords(c, model.BanRecordFilter{
		UserID: c.Param("user_id"), Status: status, Page: page, PageSize: pageSize, Order: order,
	})
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, adminBanRecordsResp{
		Total: result.Total, Page: page, PageSize: pageSize, Items: result.Items,
	})
}

type adminSessionsResp struct {
	Total    int64                    `json:"total"`
	Page     int                      `json:"page"`
	PageSize int                      `json:"page_size"`
	Items    []*model.UserSessionView `json:"items"`
}

// GetSessions GET /admin/users/{user_id}/sessions?page=1&page_size=20
// 只返回设备与会话状态，不返回 Access/Refresh Token 或任何哈希。
func (a *AdminUserApi) GetSessions(c *gin.Context) {
	if _, ok := a.requireAdmin(c); !ok {
		return
	}
	page, pageSize := adminPagination(c)
	total, items, err := a.svc.ListSessions(c, c.Param("user_id"), page, pageSize)
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, adminSessionsResp{Total: total, Page: page, PageSize: pageSize, Items: items})
}

// ForceLogout POST /admin/users/{user_id}/force-logout
// 只撤销会话与在线连接，不改变账号状态，之后允许重新登录。
func (a *AdminUserApi) ForceLogout(c *gin.Context) {
	adminID, ok := a.requireAdmin(c)
	if !ok {
		return
	}
	var req adminActionReq
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	res, err := a.svc.ForceLogout(c, adminID, c.Param("user_id"), req.Reason, adminRequestID(c, req.RequestID))
	if err != nil {
		adminError(c, err)
		return
	}
	apiresp.GinSuccess(c, res)
}

func adminPagination(c *gin.Context) (page, pageSize int) {
	page = 1
	pageSize = 20
	if v, err := strconv.Atoi(c.Query("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(c.Query("page_size")); err == nil && v > 0 {
		pageSize = v
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}
