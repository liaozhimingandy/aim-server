// Package accountadmin 编排管理员账号禁用、恢复与强制下线。
//
// 设计原则：
//   - PostgreSQL 中的 im_user.account_status 是唯一权威状态；
//   - 同一套 Guard 同时用于登录、Refresh、扫码、旧 Token 鉴权和 API 鉴权；
//   - 已有 Token 失效复用现有 auth_session / auth_refresh_token / Redis Token 撤销与黑名单；
//   - WebSocket 踢线复用 msggateway 的 KickUserOffline RPC（PlatformID=0 表示全平台）；
//   - RTC 清理复用 LiveKit RemoveParticipant/结束通话逻辑；
//   - 清理失败不回滚已经落库的禁用状态，记录 partial 供管理员用同一 request_id 重试。
package accountadmin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

var (
	ErrInvalidArgs       = errors.New("account admin: invalid arguments")
	ErrProtectedAccount  = errors.New("account admin: protected admin account")
	ErrAccountNotFound   = errors.New("account admin: account not found")
	ErrAccountDeleted    = errors.New("account admin: account has been deleted")
	ErrDisableIncomplete = errors.New("account admin: disable completed with cleanup failures")
)

// Store 由 pg.AccountStore 实现；接口便于单测注入。
type Store interface {
	GetAccountStatus(ctx context.Context, userID string) (*model.UserAccount, error)
	DisableUser(ctx context.Context, p DisableParams) (*model.UserBanRecord, bool, error)
	EnableUser(ctx context.Context, userID, operatorID, reason, requestID string, now time.Time) (*model.UserBanRecord, bool, error)
	CreateAdminOperation(ctx context.Context, operationType, userID, operatorID, reason, requestID, source string, now time.Time) (*model.UserBanRecord, bool, error)
	UpdateOperationResult(ctx context.Context, operationID, result, failureReason string, now time.Time) error
	ListBanRecords(ctx context.Context, f model.BanRecordFilter) (*model.BanRecordPage, error)
	RevokeAllUserSessions(ctx context.Context, userID, reason string, now time.Time) ([]string, error)
	ListUserSessions(ctx context.Context, userID string, page, pageSize int) (int64, []*model.UserSessionView, error)
	ExpireUserBans(ctx context.Context, limit int, now time.Time) ([]string, error)
}

// DisableParams 是传给 Store 的禁用参数。
type DisableParams struct {
	UserID          string
	OperatorAdminID string
	Reason          string
	BanType         string
	ExpireAt        *time.Time
	RequestID       string
	Source          string
	Now             time.Time
}

// Guard 由 pkg/auth/account.Guard 实现。
type Guard interface {
	Invalidate(ctx context.Context, userID string, acc *model.UserAccount) error
}

// SessionRevocationMarker 把被撤销会话写入 Redis 黑名单（复用 authn.redisRevocations）。
type SessionRevocationMarker interface {
	MarkRevoked(ctx context.Context, sessionIDs []string, ttl time.Duration) error
}

// LegacyTokenRevoker 撤销旧 Token 白名单哈希中的全部平台令牌。
type LegacyTokenRevoker interface {
	RevokeAllUserTokens(ctx context.Context, userID string) error
}

// GatewayKicker 跨节点踢掉指定用户全部平台 WebSocket，并携带明确原因。
type GatewayKicker interface {
	KickAllPlatforms(ctx context.Context, userID, reason string) error
}

// RTCCleaner 结束/移除用户在活跃单聊与群聊通话中的参与者，并清理 LiveKit 连接。
type RTCCleaner interface {
	RemoveUserFromActiveCalls(ctx context.Context, userID, reason string) error
}

type Service struct {
	store          Store
	guard          Guard
	sessionMarker  SessionRevocationMarker
	legacyTokens   LegacyTokenRevoker
	gateway        GatewayKicker
	rtc            RTCCleaner
	adminIDs       []string
	accessTokenTTL time.Duration
	now            func() time.Time
}

type Config struct {
	Store          Store
	Guard          Guard
	SessionMarker  SessionRevocationMarker
	LegacyTokens   LegacyTokenRevoker
	Gateway        GatewayKicker
	RTC            RTCCleaner
	AdminIDs       []string
	AccessTokenTTL time.Duration
}

func New(cfg Config) *Service {
	ttl := cfg.AccessTokenTTL
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	return &Service{
		store: cfg.Store, guard: cfg.Guard, sessionMarker: cfg.SessionMarker,
		legacyTokens: cfg.LegacyTokens, gateway: cfg.Gateway, rtc: cfg.RTC,
		adminIDs: cfg.AdminIDs, accessTokenTTL: ttl, now: time.Now,
	}
}

func (s *Service) SetClock(f func() time.Time) {
	if f != nil {
		s.now = f
	}
}

// DisableRequest 是 POST /admin/users/{user_id}/disable 的业务参数。
// 只采用 ban_type + expire_at 一种表达：permanent 禁止携带 expire_at；temporary 必须携带未来 expire_at。
type DisableRequest struct {
	Reason    string
	BanType   string
	ExpireAt  *time.Time
	RequestID string
}

type DisableResult struct {
	Record     *model.UserBanRecord `json:"record"`
	Changed    bool                 `json:"changed"`
	Result     string               `json:"operation_result"`
	Failures   []string             `json:"cleanup_failures,omitempty"`
	StatusCode int                  `json:"-"`
}

func (s *Service) Disable(ctx context.Context, adminID, targetUserID string, req DisableRequest) (*DisableResult, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("account admin: service not configured")
	}
	if adminID == "" || targetUserID == "" {
		return nil, ErrInvalidArgs
	}
	if adminID == targetUserID || contains(s.adminIDs, targetUserID) {
		return nil, ErrProtectedAccount
	}
	reason := strings.TrimSpace(req.Reason)
	if err := validateReason(reason); err != nil {
		return nil, err
	}
	now := s.now()
	banType := strings.ToLower(strings.TrimSpace(req.BanType))
	var expireAt *time.Time
	switch banType {
	case model.BanTypePermanent:
		if req.ExpireAt != nil {
			return nil, fmt.Errorf("%w: permanent ban must not include expire_at", ErrInvalidArgs)
		}
	case model.BanTypeTemporary:
		if req.ExpireAt == nil {
			return nil, fmt.Errorf("%w: temporary ban requires expire_at", ErrInvalidArgs)
		}
		if !req.ExpireAt.After(now) {
			return nil, fmt.Errorf("%w: expire_at must be in the future", ErrInvalidArgs)
		}
		expireAt = req.ExpireAt
	default:
		return nil, fmt.Errorf("%w: ban_type must be temporary or permanent", ErrInvalidArgs)
	}

	rec, changed, err := s.store.DisableUser(ctx, DisableParams{
		UserID: targetUserID, OperatorAdminID: adminID, Reason: reason,
		BanType: banType, ExpireAt: expireAt, RequestID: req.RequestID,
		Source: "admin_api", Now: now,
	})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	// 先刷新 Guard 缓存，保证后续登录/Refresh/旧 Token 校验立即命中禁用状态。
	var failures []string
	acc, accErr := s.store.GetAccountStatus(ctx, targetUserID)
	if accErr != nil {
		failures = append(failures, "guard_status_reload_failed")
	} else if s.guard != nil {
		if err := s.guard.Invalidate(ctx, targetUserID, acc); err != nil {
			failures = append(failures, "guard_cache_refresh_failed")
		}
	}
	failures = append(failures, s.revokeExistingAccess(ctx, targetUserID, "account_disabled")...)
	if s.rtc != nil {
		if err := s.rtc.RemoveUserFromActiveCalls(ctx, targetUserID, "account_disabled"); err != nil {
			failures = append(failures, "rtc_cleanup_failed")
		}
	}
	result := s.finishOperation(ctx, rec, changed, failures, now)
	return result, nil
}

// Enable 解除账号禁用。保留历史，不恢复旧 Token（已撤销会话需要用户重新登录）。
func (s *Service) Enable(ctx context.Context, adminID, targetUserID, reason, requestID string) (*DisableResult, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("account admin: service not configured")
	}
	if adminID == "" || targetUserID == "" {
		return nil, ErrInvalidArgs
	}
	reason = strings.TrimSpace(reason)
	if err := validateReason(reason); err != nil {
		return nil, err
	}
	now := s.now()
	rec, changed, err := s.store.EnableUser(ctx, targetUserID, adminID, reason, requestID, now)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	var failures []string
	if changed || rec == nil {
		acc, accErr := s.store.GetAccountStatus(ctx, targetUserID)
		if accErr != nil {
			failures = append(failures, "guard_status_reload_failed")
		} else if s.guard != nil {
			if acc.Status == model.AccountStatusNormal {
				if err := s.guard.Invalidate(ctx, targetUserID, nil); err != nil {
					failures = append(failures, "guard_cache_refresh_failed")
				}
			} else if err := s.guard.Invalidate(ctx, targetUserID, acc); err != nil {
				failures = append(failures, "guard_cache_refresh_failed")
			}
		}
	}
	result := s.finishOperation(ctx, rec, changed, failures, now)
	return result, nil
}

// ForceLogout 只撤销会话、旧 Token 与在线连接，不改变账号状态，用户可以重新登录。
func (s *Service) ForceLogout(ctx context.Context, adminID, targetUserID, reason, requestID string) (*DisableResult, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("account admin: service not configured")
	}
	if adminID == "" || targetUserID == "" || requestID == "" {
		return nil, fmt.Errorf("%w: operator, target and request_id are required", ErrInvalidArgs)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "force logout by admin"
	}
	if err := validateReason(reason); err != nil {
		return nil, err
	}
	now := s.now()
	rec, changed, err := s.store.CreateAdminOperation(ctx, model.BanOperationForceLogout, targetUserID,
		adminID, reason, requestID, "admin_api", now)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	failures := s.revokeExistingAccess(ctx, targetUserID, "admin_force_logout")
	if s.rtc != nil {
		if err := s.rtc.RemoveUserFromActiveCalls(ctx, targetUserID, "admin_force_logout"); err != nil {
			failures = append(failures, "rtc_cleanup_failed")
		}
	}
	return s.finishOperation(ctx, rec, changed, failures, now), nil
}

// revokeExistingAccess 撤销全平台会话与旧 Token 白名单，并断开所有 WebSocket 节点。
func (s *Service) revokeExistingAccess(ctx context.Context, userID, reason string) []string {
	var failures []string
	sessionIDs, err := s.store.RevokeAllUserSessions(ctx, userID, reason, s.now())
	if err != nil {
		failures = append(failures, "auth_session_revoke_failed")
	} else if s.sessionMarker != nil && len(sessionIDs) > 0 {
		if err := s.sessionMarker.MarkRevoked(ctx, sessionIDs, s.accessTokenTTL); err != nil {
			failures = append(failures, "session_revocation_cache_failed")
		}
	}
	if s.legacyTokens != nil {
		if err := s.legacyTokens.RevokeAllUserTokens(ctx, userID); err != nil {
			failures = append(failures, "legacy_token_revoke_failed")
		}
	}
	if s.gateway != nil {
		if err := s.gateway.KickAllPlatforms(ctx, userID, reason); err != nil {
			failures = append(failures, "gateway_kick_failed")
		}
	}
	return failures
}

func (s *Service) finishOperation(ctx context.Context, rec *model.UserBanRecord, changed bool, failures []string, now time.Time) *DisableResult {
	result := model.BanResultSuccess
	if len(failures) > 0 {
		result = model.BanResultPartial
	}
	if rec != nil && rec.OperationID != "" {
		if err := s.store.UpdateOperationResult(ctx, rec.OperationID, result, strings.Join(failures, ","), now); err != nil {
			failures = append(failures, "audit_result_update_failed")
			result = model.BanResultPartial
		}
		rec.OperationResult = result
		rec.FailureReason = strings.Join(failures, ",")
	}
	return &DisableResult{Record: rec, Changed: changed, Result: result, Failures: failures}
}

type StatusResult struct {
	UserID        string     `json:"user_id"`
	Status        string     `json:"status"`
	StatusCode    int16      `json:"status_code"`
	IsDisabled    bool       `json:"is_disabled"`
	Reason        string     `json:"reason,omitempty"`
	DisabledAt    *time.Time `json:"disabled_at,omitempty"`
	DisabledUntil *time.Time `json:"disabled_until,omitempty"`
	DisabledBy    string     `json:"disabled_by,omitempty"`
	Restored      bool       `json:"restored"`
	RestoredAt    *time.Time `json:"restored_at,omitempty"`
	RestoredBy    string     `json:"restored_by,omitempty"`
	ReleaseReason string     `json:"release_reason,omitempty"`
}

func (s *Service) GetStatus(ctx context.Context, userID string) (*StatusResult, error) {
	acc, err := s.store.GetAccountStatus(ctx, userID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	now := s.now()
	effective := acc.EffectiveStatus(now)
	res := &StatusResult{
		UserID: userID, Status: statusName(effective), StatusCode: effective,
		IsDisabled: effective == model.AccountStatusDisabled,
		Reason:     acc.Reason, DisabledAt: acc.DisabledAt, DisabledUntil: acc.DisabledUntil,
		DisabledBy: acc.DisabledBy,
	}
	// restored 表示最近一次管理动作是恢复；若恢复后再次被禁用则只看当前有效状态。
	page, lerr := s.store.ListBanRecords(ctx, model.BanRecordFilter{UserID: userID, Page: 1, PageSize: 1, Order: "desc"})
	if lerr == nil && page != nil && len(page.Items) > 0 {
		last := page.Items[0]
		if ((last.OperationType == model.BanOperationEnable || last.OperationType == model.BanOperationAutoExpire) &&
			last.Status == model.BanStatusCompleted) || last.Status == model.BanStatusExpired {
			if effective != model.AccountStatusDisabled {
				res.Restored = true
				res.RestoredAt = last.ReleasedAt
				if res.RestoredAt == nil {
					t := last.OperationTime
					res.RestoredAt = &t
				}
				res.RestoredBy = last.ReleasedBy
				if res.RestoredBy == "" {
					res.RestoredBy = last.OperatorAdminID
				}
				res.ReleaseReason = last.ReleaseReason
				if res.ReleaseReason == "" {
					res.ReleaseReason = last.Reason
				}
			}
		}
	}
	return res, nil
}

func (s *Service) ListBanRecords(ctx context.Context, f model.BanRecordFilter) (*model.BanRecordPage, error) {
	if f.UserID == "" {
		return nil, ErrInvalidArgs
	}
	page, err := s.store.ListBanRecords(ctx, f)
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (s *Service) ListSessions(ctx context.Context, userID string, page, pageSize int) (int64, []*model.UserSessionView, error) {
	if userID == "" {
		return 0, nil, ErrInvalidArgs
	}
	if _, err := s.store.GetAccountStatus(ctx, userID); err != nil {
		return 0, nil, mapStoreErr(err)
	}
	return s.store.ListUserSessions(ctx, userID, page, pageSize)
}

func statusName(status int16) string {
	switch status {
	case model.AccountStatusNormal:
		return "normal"
	case model.AccountStatusDisabled:
		return "disabled"
	case model.AccountStatusDeleted:
		return "deleted"
	default:
		return "unknown"
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func mapStoreErr(err error) error {
	switch {
	case errors.Is(err, model.ErrAccountNotFound):
		return ErrAccountNotFound
	case errors.Is(err, model.ErrAccountDeleted):
		return ErrAccountDeleted
	case errors.Is(err, model.ErrRequestIDConflict):
		return fmt.Errorf("%w: request_id conflict", ErrInvalidArgs)
	case errors.Is(err, model.ErrNotFound):
		return ErrAccountNotFound
	default:
		return err
	}
}

// validateReason 防止管理员把密码、Access/Refresh Token 等原始凭证误填入审计原因。
func validateReason(reason string) error {
	if reason == "" {
		return fmt.Errorf("%w: reason is required", ErrInvalidArgs)
	}
	if len([]rune(reason)) > 500 {
		return fmt.Errorf("%w: reason too long", ErrInvalidArgs)
	}
	lower := strings.ToLower(reason)
	for _, marker := range []string{"bearer ", "access_token", "refresh_token", "password=", "authorization:", "eyj"} {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("%w: reason must not contain credentials", ErrInvalidArgs)
		}
	}
	return nil
}
