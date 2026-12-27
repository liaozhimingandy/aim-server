package api

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"aim/aim-server/pkg/auth/account"
	"aim/aim-server/pkg/auth/aimtoken"
	"aim/aim-server/pkg/auth/logto"
	"aim/aim-server/pkg/auth/service"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/cache"
	"aim/aim-server/pkg/common/storage/cache/cachekey"
	redisCache "aim/aim-server/pkg/common/storage/cache/redis"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-protocol/msggateway"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// AuthnApi 提供 Logto 统一认证、AIM 令牌、设备管理与扫码登录的 HTTP 入口。
//
// 与既有 /auth/get_user_token（管理员代发 token）并存但不互相依赖：
// 新链路只认 Logto 身份 + AIM 自己的会话/设备，旧链路保持原行为，避免破坏已上线客户端。
type AuthnApi struct {
	svc    *service.Service
	tokens *aimtoken.Signer

	// 以下依赖用于装配同一进程内的管理员账号管控 Service，共享同一 PG/Redis/Guard。
	pgdb        *pg.DB
	rdb         redis.UniversalClient
	guard       *account.Guard
	revocations *redisRevocations
	gwClient    discovery.SvcDiscoveryRegistry
	gwRegister  string
}

// redisRevocations 用 Redis 记录被撤销的会话：Access Token 未过期但会话已撤销时必须立刻失效。
type redisRevocations struct {
	rdb redis.UniversalClient
}

func (r *redisRevocations) MarkRevoked(ctx context.Context, sessionIDs []string, ttl time.Duration) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	pipe := r.rdb.Pipeline()
	for _, id := range sessionIDs {
		pipe.Set(ctx, cachekey.GetRevokedSessionKey(id), "1", cachekey.RevokedSessionTTL(ttl))
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (r *redisRevocations) IsRevoked(ctx context.Context, sessionID string) (bool, error) {
	n, err := r.rdb.Exists(ctx, cachekey.GetRevokedSessionKey(sessionID)).Result()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// gwKicker 通过 msggateway 的 KickUserOffline 关闭指定用户在某个平台的 WebSocket。
type gwKicker struct {
	client       discovery.SvcDiscoveryRegistry
	registerName string
}

func (k *gwKicker) Kick(ctx context.Context, userID string, platformID int32) error {
	conns, err := k.client.GetConns(ctx, k.registerName)
	if err != nil {
		return err
	}
	var lastErr error
	for _, conn := range conns {
		if _, err := msggateway.NewMsgGatewayClient(conn).KickUserOffline(ctx, &msggateway.KickUserOfflineReq{
			KickUserIDList: []string{userID},
			PlatformID:     platformID,
		}); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

// NewAuthnApi 装配统一认证服务。局部失败时只禁用新链路并打日志，
// 保证已经上线的 IM 功能不会因为 Logto 配置缺失而整体不可用。
func NewAuthnApi(ctx context.Context, cfg *Config, client discovery.SvcDiscoveryRegistry) (*AuthnApi, error) {
	authCfg := cfg.API.Authn
	logtoClient, err := logto.NewClient(logto.Config{
		Issuer:           authCfg.Logto.Issuer,
		ClientID:         authCfg.Logto.ClientID,
		Audiences:        authCfg.Logto.Audiences,
		RequireAudience:  authCfg.Logto.RequireAudience,
		AllowOpaqueToken: authCfg.Logto.AllowOpaqueToken,
	})
	if err != nil {
		return nil, err
	}

	pgdb, err := pg.OpenShared(ctx, cfg.Postgres)
	if err != nil {
		return nil, err
	}
	rdb, err := redisutil.NewRedisClient(ctx, cfg.Redis.Build())
	if err != nil {
		return nil, err
	}

	accessTTL := time.Duration(authCfg.TokenPolicy.AccessTokenMinutes) * time.Minute
	refreshTTL := time.Duration(authCfg.TokenPolicy.RefreshTokenDays) * 24 * time.Hour
	signer, err := aimtoken.NewSigner(cfg.Share.Secret, accessTTL, refreshTTL)
	if err != nil {
		return nil, err
	}

	// Access Token 进既有 Redis 白名单的过期天数（白名单 TTL 以天为单位，向上取整）。
	expireDays := int64((accessTTL + 23*time.Hour) / (24 * time.Hour))
	var registry cache.TokenModel = redisCache.NewTokenCacheModel(rdb, expireDays)

	guard := account.NewGuard(pg.NewAccountStore(pgdb), rdb)
	revocations := &redisRevocations{rdb: rdb}

	svc := service.New(
		pg.NewAuthStore(pgdb),
		revocations,
		registry,
		&gwKicker{client: client, registerName: cfg.Share.RpcRegisterName.MessageGateway},
		logtoClient,
		signer,
		service.Config{
			LoginQRTicketPrefix: authCfg.QRLogin.TicketPrefix,
			QRExpire:            time.Duration(authCfg.QRLogin.ExpireSeconds) * time.Second,
			QRPollInterval:      time.Duration(authCfg.QRLogin.PollIntervalMillis) * time.Millisecond,
			AccessTTL:           accessTTL,
			RefreshTTL:          refreshTTL,
			AutoProvision:       authCfg.AutoProvision,
		},
	)
	// 统一账号禁用守卫：登录 / Refresh / 扫码 / Access Token 鉴权全部经过它。
	svc.SetAccountGuard(guard)
	attachDeviceNotifier(ctx, svc, cfg, client)
	attachAimTeamNotifier(ctx, svc, cfg, client, pgdb)
	return &AuthnApi{
		svc: svc, tokens: signer, pgdb: pgdb, rdb: rdb, guard: guard,
		revocations: revocations, gwClient: client,
		gwRegister: cfg.Share.RpcRegisterName.MessageGateway,
	}, nil
}

// ------------------------------------------------------------- 请求 / 响应 ---

type devicePayload struct {
	DeviceID   string `json:"device_id"`
	DeviceType string `json:"device_type"`
	DeviceName string `json:"device_name"`
	Platform   string `json:"platform"`
	OSVersion  string `json:"os_version"`
	AppVersion string `json:"app_version"`
}

func (p devicePayload) toInput() service.DeviceInput {
	return service.DeviceInput{
		DeviceID:   p.DeviceID,
		DeviceType: p.DeviceType,
		DeviceName: p.DeviceName,
		Platform:   p.Platform,
		OSVersion:  p.OSVersion,
		AppVersion: p.AppVersion,
	}
}

type exchangeReq struct {
	devicePayload
}

type tokenResp struct {
	UserID           string `json:"user_id"`
	DeviceID         string `json:"device_id"`
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshExpiresIn int    `json:"refresh_expires_in"`
	Platform         string `json:"platform"`
	Nickname         string `json:"nickname"`
	FaceURL          string `json:"face_url"`
}

func newTokenResp(r *service.LoginResult) tokenResp {
	return tokenResp{
		UserID:           r.UserID,
		DeviceID:         r.DeviceID,
		AccessToken:      r.AccessToken,
		RefreshToken:     r.RefreshToken,
		TokenType:        "Bearer",
		ExpiresIn:        int(time.Until(r.AccessExpiresAt) / time.Second),
		RefreshExpiresIn: int(time.Until(r.RefreshExpiresAt) / time.Second),
		Platform:         r.Platform,
		Nickname:         r.Nickname,
		FaceURL:          r.FaceURL,
	}
}

type refreshReq struct {
	RefreshToken string `json:"refresh_token"`
	DeviceID     string `json:"device_id"`
}

type qrCreateReq struct {
	devicePayload
}

type qrCreateResp struct {
	QRLoginID    string `json:"qr_login_id"`
	QRCode       string `json:"qr_code"`
	ExpiresIn    int    `json:"expires_in"`
	PollInterval int    `json:"poll_interval"`
	PollSecret   string `json:"poll_secret"`
}

type qrScanReq struct {
	QRCode string `json:"qr_code"`
	Ticket string `json:"ticket"`
}

type qrScanResp struct {
	QRLoginID  string `json:"qr_login_id"`
	Status     string `json:"status"`
	DeviceType string `json:"device_type"`
	DeviceName string `json:"device_name"`
	Platform   string `json:"platform"`
	IP         string `json:"ip"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
}

type qrConfirmReq struct {
	QRLoginID string `json:"qr_login_id"`
	Action    string `json:"action"` // approve | reject
}

type qrPollReq struct {
	QRLoginID  string `json:"qr_login_id"`
	PollSecret string `json:"poll_secret"`
}

type qrPollResp struct {
	Status  string     `json:"status"`
	Message string     `json:"message"`
	Login   *tokenResp `json:"login,omitempty"`
}

type qrCancelReq struct {
	QRLoginID  string `json:"qr_login_id"`
	PollSecret string `json:"poll_secret"`
}

type qrStatusResp struct {
	Status string `json:"status"`
}

type deviceItem struct {
	DeviceID     string `json:"device_id"`
	DeviceType   string `json:"device_type"`
	DeviceName   string `json:"device_name"`
	Platform     string `json:"platform"`
	OSVersion    string `json:"os_version"`
	AppVersion   string `json:"app_version"`
	Status       string `json:"status"`
	IsCurrent    bool   `json:"is_current"`
	FirstLoginAt string `json:"first_login_at"`
	LastLoginAt  string `json:"last_login_at"`
	LastActiveAt string `json:"last_active_at"`
}

type deviceListResp struct {
	Devices []deviceItem `json:"devices"`
}

type logoutAllResp struct {
	RevokedSessions int `json:"revoked_sessions"`
}

// ------------------------------------------------------------------ 中间件 ---

// aimClaimsKey 保存已校验的 AIM Access Token 声明。
const aimClaimsKey = "aimn_claims"

// requireAIM 校验 Authorization: Bearer <AIM Access Token>。
// 与既有的 GinParseToken 不同，本中间件对 GET/POST 一律生效（设备列表是 GET）。
func (a *AuthnApi) requireAIM(c *gin.Context) {
	raw := bearerToken(c)
	if raw == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.WrapMsg("missing Authorization Bearer token"))
		c.Abort()
		return
	}
	claims, err := a.svc.Authenticate(c, raw)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		c.Abort()
		return
	}
	c.Set(aimClaimsKey, claims)
	c.Set("opUserID", claims.UserID)
	c.Next()
}

func bearerToken(c *gin.Context) string {
	h := c.GetHeader("Authorization")
	if h == "" {
		return ""
	}
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func claimsOf(c *gin.Context) *aimtoken.Claims {
	v, ok := c.Get(aimClaimsKey)
	if !ok {
		return nil
	}
	claims, _ := v.(*aimtoken.Claims)
	return claims
}

// mapAuthnErr 把业务错误映射为 API 错误码。
// 200 + errCode 是 AIM 现有 API 的统一约定，因此这里只决定 errCode/errMsg，不单独改 HTTP 状态。
func mapAuthnErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := account.IsDisabled(err); ok {
		return servererrs.ErrAccountDisabled.WrapMsg("account has been disabled")
	}
	switch {
	case errors.Is(err, account.ErrGuardUnavailable):
		return servererrs.ErrInternalServer.WrapMsg("account status guard unavailable")
	case errors.Is(err, service.ErrUnauthorized),
		errors.Is(err, service.ErrSessionRevoked),
		errors.Is(err, service.ErrInvalidRefresh),
		errors.Is(err, service.ErrPollSecretInvalid),
		errors.Is(err, service.ErrQRAlreadyClaimed):
		return servererrs.ErrTokenInvalid.WrapMsg(err.Error())
	case errors.Is(err, service.ErrMobileOnly),
		errors.Is(err, service.ErrDeviceRevoked),
		errors.Is(err, service.ErrDeviceBound),
		errors.Is(err, service.ErrQRForbidden),
		errors.Is(err, service.ErrRefreshReused):
		return errs.ErrNoPermission.WrapMsg(err.Error())
	case errors.Is(err, service.ErrInvalidDeviceInput),
		errors.Is(err, service.ErrQRNotFound),
		errors.Is(err, service.ErrQRState),
		errors.Is(err, service.ErrDeviceNotFound),
		errors.Is(err, service.ErrTooManyPolls):
		return errs.ErrArgs.WrapMsg(err.Error())
	default:
		return err
	}
}

// -------------------------------------------------------------- 登录相关接口 ---

// ExchangeLogto POST /auth/logto/exchange
// 只有移动端可以调用：请求体里的 device_type 必须是 android/ios。
func (a *AuthnApi) ExchangeLogto(c *gin.Context) {
	var req exchangeReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	logtoToken := bearerToken(c)
	if logtoToken == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.WrapMsg("missing Logto access token"))
		return
	}
	res, err := a.svc.ExchangeLogto(c, logtoToken, req.toInput())
	if err != nil {
		log.ZWarn(c, "logto exchange failed", err, "deviceID", req.DeviceID, "deviceType", req.DeviceType)
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, newTokenResp(res))
}

// RefreshToken POST /auth/token/refresh
func (a *AuthnApi) RefreshToken(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	res, err := a.svc.Refresh(c, req.RefreshToken, req.DeviceID)
	if err != nil {
		log.ZWarn(c, "refresh token failed", err, "deviceID", req.DeviceID)
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, newTokenResp(res))
}

// ------------------------------------------------------------- 扫码登录接口 ---

// QRCreate POST /auth/qr/create
func (a *AuthnApi) QRCreate(c *gin.Context) {
	var req qrCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	res, err := a.svc.CreateQR(c, req.toInput(), c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, qrCreateResp{
		QRLoginID:    res.QRLoginID,
		QRCode:       res.QRCode,
		ExpiresIn:    res.ExpiresIn,
		PollInterval: res.PollInterval,
		PollSecret:   res.PollSecret,
	})
}

// QRScan POST /auth/qr/scan
func (a *AuthnApi) QRScan(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req qrScanReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	ticket := req.Ticket
	if ticket == "" {
		ticket = req.QRCode
	}
	info, err := a.svc.ScanQR(c, claims.UserID, ticket)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, qrScanResp{
		QRLoginID:  info.QRLoginID,
		Status:     info.Status,
		DeviceType: info.DeviceType,
		DeviceName: info.DeviceName,
		Platform:   info.Platform,
		IP:         info.IP,
		CreatedAt:  info.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt:  info.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// QRConfirm POST /auth/qr/confirm
func (a *AuthnApi) QRConfirm(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req qrConfirmReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	approve := strings.EqualFold(req.Action, "approve")
	if !approve && !strings.EqualFold(req.Action, "reject") {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("action must be approve or reject"))
		return
	}
	status, err := a.svc.ConfirmQR(c, claims.UserID, req.QRLoginID, approve)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, qrStatusResp{Status: status})
}

// QRPoll POST /auth/qr/poll
func (a *AuthnApi) QRPoll(c *gin.Context) {
	var req qrPollReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	res, err := a.svc.PollQR(c, req.QRLoginID, req.PollSecret)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	out := qrPollResp{Status: res.Status, Message: res.Message}
	if res.Login != nil {
		t := newTokenResp(res.Login)
		out.Login = &t
	}
	apiresp.GinSuccess(c, out)
}

// QRCancel POST /auth/qr/cancel
func (a *AuthnApi) QRCancel(c *gin.Context) {
	var req qrCancelReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	status, err := a.svc.CancelQR(c, req.QRLoginID, req.PollSecret)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, qrStatusResp{Status: status})
}

// ------------------------------------------------------------- 设备管理接口 ---

// Devices GET /auth/devices
func (a *AuthnApi) Devices(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	list, err := a.svc.ListDevices(c, claims.UserID, claims.DeviceID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	out := deviceListResp{Devices: make([]deviceItem, 0, len(list))}
	for _, d := range list {
		out.Devices = append(out.Devices, deviceItem{
			DeviceID:     d.DeviceID,
			DeviceType:   d.DeviceType,
			DeviceName:   d.DeviceName,
			Platform:     d.Platform,
			OSVersion:    d.OSVersion,
			AppVersion:   d.AppVersion,
			Status:       d.Status,
			IsCurrent:    d.IsCurrent,
			FirstLoginAt: d.FirstLoginAt,
			LastLoginAt:  d.LastLoginAt,
			LastActiveAt: d.LastActiveAt,
		})
	}
	apiresp.GinSuccess(c, out)
}

// DeviceEvents GET /auth/devices/events?since_ms=...
// 设备登录事件补偿查询：实时 BusinessNotification 丢失、应用在后台或刚恢复网络时，
// 客户端用上次游标拉取遗漏的登录事件并刷新设备列表。
func (a *AuthnApi) DeviceEvents(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var sinceMillis int64
	if raw := strings.TrimSpace(c.Query("since_ms")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid since_ms"))
			return
		}
		sinceMillis = v
	}
	events, serverTime, err := a.svc.ListDeviceLoginEvents(c, claims.UserID, claims.DeviceID, sinceMillis)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, struct {
		Events     []model.DeviceEvent `json:"events"`
		ServerTime int64               `json:"server_time"`
	}{Events: events, ServerTime: serverTime})
}

// RevokeDevice POST /auth/devices/:device_id/revoke
func (a *AuthnApi) RevokeDevice(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	deviceID := c.Param("device_id")
	if err := a.svc.RevokeDevice(c, claims.UserID, deviceID, "user_revoked"); err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, gin.H{"device_id": deviceID, "status": "revoked"})
}

// Logout POST /auth/logout
func (a *AuthnApi) Logout(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	if err := a.svc.Logout(c, claims.UserID, claims.SessionID, claims.PlatformID); err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"status": "signed_out"})
}

// LogoutAll POST /auth/logout-all
func (a *AuthnApi) LogoutAll(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	n, err := a.svc.LogoutAll(c, claims.UserID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, logoutAllResp{RevokedSessions: n})
}

// LogoutOtherDevices POST /auth/devices/revoke-others
// 保留当前手机登录态，下线该账号在其它端（Web/其它手机）的全部会话。
func (a *AuthnApi) LogoutOtherDevices(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	n, err := a.svc.LogoutOtherDevices(c, claims.UserID, claims.DeviceID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"revoked_devices": n})
}

type settingsPayload struct {
	Values map[string]any `json:"values"`
}

// GetSettings GET /auth/settings
// 读取当前用户保存在 im_user.ex.settings 中的多端同步配置；未写入过时返回空 values。
func (a *AuthnApi) GetSettings(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	doc, err := a.svc.GetUserSettings(c, claims.UserID)
	if err != nil {
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, doc)
}

// UpdateSettings POST /auth/settings
// 保存当前用户的多端同步配置到 im_user.ex.settings，返回服务端更新时间。
func (a *AuthnApi) UpdateSettings(c *gin.Context) {
	claims := claimsOf(c)
	if claims == nil {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req settingsPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid settings body: "+err.Error()))
		return
	}
	doc, err := a.svc.SaveUserSettings(c, claims.UserID, req.Values)
	if err != nil {
		if errors.Is(err, service.ErrInvalidSettings) {
			apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid settings payload"))
			return
		}
		apiresp.GinError(c, mapAuthnErr(err))
		return
	}
	apiresp.GinSuccess(c, doc)
}
