package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"aim/aim-server/pkg/auth/aimtoken"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/log"
)

// ExchangeLogto 是移动端登录的核心：Logto 访问令牌 → AIM 用户/设备 → AIM 会话 → AIM 双令牌。
//
// 安全要点：
//   - Logto 令牌必须通过服务端校验（签名/iss/aud/exp/alg/kid），客户端自报的任何身份字段都不参与；
//   - device_type 只允许 android / ios：Web、Desktop 不能直接换 Token，必须扫码；
//   - 同一 device_id 同一时间只允许一个账号登录；其他账号在该设备登录时自动撤销旧账号会话并接管设备。
func (s *Service) ExchangeLogto(ctx context.Context, logtoAccessToken string, in DeviceInput) (*LoginResult, error) {
	identity, err := s.logto.VerifyAccessToken(ctx, logtoAccessToken)
	if err != nil {
		log.ZWarn(ctx, "logto token rejected", err)
		return nil, ErrUnauthorized
	}
	in.DeviceType = strings.ToLower(strings.TrimSpace(in.DeviceType))
	in.Platform = strings.ToLower(strings.TrimSpace(in.Platform))
	if in.DeviceType != model.DeviceTypeAndroid && in.DeviceType != model.DeviceTypeIOS {
		// 平台字段不可作为安全依据，真正拦住 Web/Desktop 的是这里：只允许移动端设备类型。
		return nil, ErrMobileOnly
	}
	if err := validateDeviceInput(in); err != nil {
		return nil, err
	}

	userID, nickname, faceURL, created, err := s.resolveUser(ctx, identity)
	if err != nil {
		return nil, err
	}
	// 账号状态检查必须在签发 Token、创建设备/会话之前完成。
	if err := s.checkAccount(ctx, userID); err != nil {
		return nil, err
	}

	// 登录通知的判定依据全部来自服务端可信数据：
	//   - 是否新建设备：DeviceID 是否已存在于该用户的设备记录里；
	//   - 是否首次登录：该用户在本次登录前是否压根没有设备记录。
	// 客户端上报的设备名只用于展示，不参与「是否新设备」的判断。
	knownDevices, derr := s.store.ListDevices(ctx, userID)
	if derr != nil {
		knownDevices = nil
	}
	firstLogin := len(knownDevices) == 0
	deviceKnown := false
	for _, d := range knownDevices {
		if d != nil && d.DeviceID == in.DeviceID {
			deviceKnown = true
			break
		}
	}

	device, ownership, err := s.store.UpsertDevice(ctx, newID(), &model.Device{
		UserID:     userID,
		DeviceID:   in.DeviceID,
		DeviceType: in.DeviceType,
		DeviceName: in.DeviceName,
		Platform:   in.Platform,
		OSVersion:  in.OSVersion,
		AppVersion: in.AppVersion,
	})
	if err != nil {
		return nil, err
	}
	// 设备从旧账号切换到当前账号：旧账号的会话/Refresh Token 已撤销，立即吊销缓存并踢下线。
	if err := s.revokePreviousDeviceOwner(ctx, ownership); err != nil {
		return nil, err
	}
	// 移动端（android/ios）合计只允许保留一台登录端：踢掉该用户旧的移动端设备/旧会话。
	if err := s.enforceSingleDeviceLogin(ctx, userID, device); err != nil {
		return nil, err
	}

	pair, err := s.issueSession(ctx, userID, device, in.DeviceType)
	if err != nil {
		return nil, err
	}
	pair.Nickname, pair.FaceURL = nickname, faceURL
	// 只有登录真正成功（会话签发完成）才发通知：登录失败不得产生「登录成功」提醒。
	s.emitLoginEvents(userID, identity.Subject, pair.SessionID, device, created, firstLogin, !deviceKnown)
	return &LoginResult{TokenPair: *pair, Platform: in.DeviceType}, nil
}

// issueSession 创建会话并签发 AIM 双令牌。
func (s *Service) issueSession(ctx context.Context, userID string, device *model.Device, deviceType string) (*TokenPair, error) {
	if err := s.checkAccount(ctx, userID); err != nil {
		return nil, err
	}
	now := s.now()
	sessionID := newID()
	refreshExpire := now.Add(s.tokens.RefreshTTL())
	if err := s.store.CreateSession(ctx, &model.AuthSession{
		ID:        sessionID,
		UserID:    userID,
		DeviceID:  device.DeviceID,
		Platform:  deviceType,
		ExpiresAt: refreshExpire,
	}); err != nil {
		return nil, err
	}
	return s.mint(ctx, userID, device.DeviceID, sessionID, s.platformIDForDevice(device))
}

// mint 签发 Access + Refresh，并把 Access 写入既有 Redis 白名单。
func (s *Service) mint(ctx context.Context, userID, deviceID, sessionID string, platformID int) (*TokenPair, error) {
	access, accessExp, err := s.tokens.IssueAccess(userID, platformID, deviceID, sessionID)
	if err != nil {
		return nil, err
	}
	refreshRaw, err := aimtoken.RandomToken(32)
	if err != nil {
		return nil, err
	}
	refreshExp := s.now().Add(s.tokens.RefreshTTL())
	if err := s.store.CreateRefreshToken(ctx, &model.RefreshToken{
		ID:        newID(),
		SessionID: sessionID,
		UserID:    userID,
		DeviceID:  deviceID,
		TokenHash: aimtoken.HashToken(refreshRaw),
		ExpiresAt: refreshExp,
	}); err != nil {
		return nil, err
	}
	// AIM Token 必须进既有的 Redis Token 白名单，否则 msggateway / API 中间件会判定 token 不存在。
	if s.registry != nil {
		if err := s.registry.SetTokenFlagEx(ctx, userID, platformID, access, tokenFlagNormal); err != nil {
			return nil, err
		}
	}
	return &TokenPair{
		UserID:           userID,
		DeviceID:         deviceID,
		SessionID:        sessionID,
		AccessToken:      access,
		RefreshToken:     refreshRaw,
		AccessExpiresAt:  accessExp,
		RefreshExpiresAt: refreshExp,
	}, nil
}

// tokenFlagNormal 必须等于 aim-protocol/constant.NormalToken。
// 注意：白名单里的 flag 语义是 constant.NormalToken=0 / InValidToken=1 / KickedToken=2，
// controller.checkToken 会删除「flag != NormalToken」的令牌，写成 1 会让新签发令牌在首次
// ParseToken 时被判为无效并删除，整条 IM 登录链路直接失败。
const tokenFlagNormal = 0

// Refresh 用 Refresh Token 换取新的 AIM 双令牌。
//
// 语义：
//   - 服务端只存哈希，明文比对 → 命中即原子置为已用（只能成功一次）；
//   - 每次刷新轮换 Refresh Token，旧 token 立即失效；
//   - 旧 token 被再次使用视为重放：撤销该会话的全部令牌（fail safe），并返回错误；
//   - 设备已撤销 / 会话已撤销时拒绝刷新。
func (s *Service) Refresh(ctx context.Context, refreshToken, deviceID string) (*LoginResult, error) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" || deviceID == "" {
		return nil, ErrInvalidRefresh
	}
	newRefresh, err := aimtoken.RandomToken(32)
	if err != nil {
		return nil, err
	}
	rec, err := s.store.ConsumeRefreshToken(ctx, aimtoken.HashToken(refreshToken), aimtoken.HashToken(newRefresh))
	switch {
	case errors.Is(err, model.ErrRefreshTokenReused):
		// 客户端可能因为响应丢失、超时或进程被杀而用同一个 Refresh Token 重试。
		if res := s.reissueWithinGrace(ctx, refreshToken, deviceID); res != nil {
			return res, nil
		}
		// 真重放：说明令牌可能已泄露。撤销整个会话，强制重新登录。
		if sid := s.sessionIDByTokenHash(ctx, refreshToken); sid != "" {
			_ = s.revokeSessions(ctx, []string{sid}, "refresh token replay detected", nil)
		}
		return nil, ErrRefreshReused
	case err != nil:
		if errors.Is(err, model.ErrNotFound) {
			return nil, ErrInvalidRefresh
		}
		return nil, err
	}
	if rec.DeviceID != deviceID {
		return nil, ErrInvalidRefresh
	}

	session, err := s.store.TakeSession(ctx, rec.SessionID)
	if err != nil {
		return nil, ErrInvalidRefresh
	}
	if session.Status != model.SessionStatusActive || session.RevokedAt != nil {
		return nil, ErrSessionRevoked
	}
	device, err := s.store.TakeDevice(ctx, rec.DeviceID)
	if err != nil {
		return nil, ErrInvalidRefresh
	}
	if device.Status != model.DeviceStatusActive {
		return nil, ErrDeviceRevoked
	}
	// Refresh 必须重新检查账号状态：被禁用后即使 Refresh Token 未被撤销，也不能换出新 Access Token。
	if err := s.checkAccount(ctx, rec.UserID); err != nil {
		_ = s.revokeSessions(ctx, []string{rec.SessionID}, "account_disabled", nil)
		return nil, err
	}

	platformID := s.platformIDForDevice(device)
	access, accessExp, err := s.tokens.IssueAccess(rec.UserID, platformID, rec.DeviceID, rec.SessionID)
	if err != nil {
		return nil, err
	}
	refreshExp := s.now().Add(s.tokens.RefreshTTL())
	if err := s.store.CreateRefreshToken(ctx, &model.RefreshToken{
		ID:        newID(),
		SessionID: rec.SessionID,
		UserID:    rec.UserID,
		DeviceID:  rec.DeviceID,
		TokenHash: aimtoken.HashToken(newRefresh),
		ExpiresAt: refreshExp,
	}); err != nil {
		return nil, err
	}
	if err := s.store.MarkSessionRefreshed(ctx, rec.SessionID, refreshExp); err != nil {
		return nil, err
	}
	if s.registry != nil {
		if err := s.registry.SetTokenFlagEx(ctx, rec.UserID, platformID, access, tokenFlagNormal); err != nil {
			return nil, err
		}
	}
	nickname, faceURL, _ := s.store.TakeUser(ctx, rec.UserID)
	return &LoginResult{
		TokenPair: TokenPair{
			UserID:           rec.UserID,
			DeviceID:         rec.DeviceID,
			SessionID:        rec.SessionID,
			AccessToken:      access,
			RefreshToken:     newRefresh,
			AccessExpiresAt:  accessExp,
			RefreshExpiresAt: refreshExp,
			Nickname:         nickname,
			FaceURL:          faceURL,
		},
		Platform: device.DeviceType,
	}, nil
}

// refreshReuseGrace 是「已消费的 Refresh Token 被再次使用」的幂等宽限窗口。
//
// 移动端在响应丢失、请求超时或进程被杀时，会用同一个 Refresh Token 立即重试；
// 严格的一次性语义会把这种重试判成重放并撤销整个会话，用户被迫重新登录。
// 宽限窗口内且请求来自同一设备的重复使用按「重试」处理：按同一会话重新签发一对令牌，
// 会话保持有效。超出窗口、设备不匹配或状态异常时仍按重放处理（撤销会话）。
const refreshReuseGrace = 60 * time.Second

// reissueWithinGrace 判断这次「已用过的 Refresh Token」是否属于客户端重试。
// 满足条件时按同一会话重新签发令牌并返回结果；任何条件不满足都返回 nil，
// 由调用方按真正的重放处理（撤销会话并返回 ErrRefreshReused）。
func (s *Service) reissueWithinGrace(ctx context.Context, refreshToken, deviceID string) *LoginResult {
	used, err := s.store.FindRefreshToken(ctx, aimtoken.HashToken(refreshToken))
	if err != nil || used == nil || used.UsedAt == nil {
		return nil
	}
	if used.DeviceID != deviceID {
		return nil
	}
	age := s.now().Sub(*used.UsedAt)
	if age < 0 || age > refreshReuseGrace {
		return nil
	}
	session, err := s.store.TakeSession(ctx, used.SessionID)
	if err != nil || session.Status != model.SessionStatusActive || session.RevokedAt != nil {
		return nil
	}
	device, err := s.store.TakeDevice(ctx, used.DeviceID)
	if err != nil || device.Status != model.DeviceStatusActive {
		return nil
	}
	if err := s.checkAccount(ctx, used.UserID); err != nil {
		return nil
	}
	log.ZWarn(ctx, "refresh token reused within grace window, reissuing tokens", nil,
		"userID", used.UserID, "deviceID", used.DeviceID, "usedAgoMs", age.Milliseconds())
	pair, err := s.mint(ctx, used.UserID, used.DeviceID, used.SessionID, s.platformIDForDevice(device))
	if err != nil {
		return nil
	}
	if err := s.store.MarkSessionRefreshed(ctx, used.SessionID, pair.RefreshExpiresAt); err != nil {
		return nil
	}
	nickname, faceURL, _ := s.store.TakeUser(ctx, used.UserID)
	pair.Nickname, pair.FaceURL = nickname, faceURL
	return &LoginResult{TokenPair: *pair, Platform: device.DeviceType}
}

// sessionIDByTokenHash 在重放场景下反查会话（哈希表里仍留有已用记录）。
func (s *Service) sessionIDByTokenHash(ctx context.Context, refreshToken string) string {
	if finder, ok := s.store.(interface {
		SessionIDByTokenHash(ctx context.Context, hash string) (string, error)
	}); ok {
		if id, err := finder.SessionIDByTokenHash(ctx, aimtoken.HashToken(refreshToken)); err == nil {
			return id
		}
	}
	return ""
}

// Authenticate 校验 AIM Access Token：JWT 签名与声明 + 会话/设备状态 + 撤销黑名单。
// 返回的 claims 供 HTTP 中间件与业务接口使用。
func (s *Service) Authenticate(ctx context.Context, raw string) (*aimtoken.Claims, error) {
	claims, err := s.tokens.ParseAccess(strings.TrimSpace(raw))
	if err != nil {
		return nil, ErrUnauthorized
	}
	if claims.SessionID != "" && s.revocation != nil {
		revoked, rerr := s.revocation.IsRevoked(ctx, claims.SessionID)
		if rerr != nil {
			// 黑名单不可用时 fail closed：宁可让用户重试，也不放行可能已被撤销的令牌。
			return nil, ErrUnauthorized
		}
		if revoked {
			return nil, ErrSessionRevoked
		}
	}
	// 账号被禁用后，即使客户端仍持有未过期的 Access Token，也必须立即拒绝。
	if err := s.checkAccount(ctx, claims.UserID); err != nil {
		return nil, err
	}
	return claims, nil
}

// revokeSessions 撤销会话：DB 记录 + 撤销黑名单 + 踢掉对应 WebSocket。
// 黑名单写入失败必须向上暴露：DB 已置 revoked、但 Access Token 在过期前仍可用，
// 只记日志会让「已登出」变成假象（与 RevokeDevice 的处理保持一致）。
func (s *Service) revokeSessions(ctx context.Context, sessionIDs []string, reason string, platforms map[int]struct{}) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	if err := s.store.RevokeSessions(ctx, sessionIDs, reason, s.now()); err != nil {
		return err
	}
	if s.revocation != nil {
		if err := s.revocation.MarkRevoked(ctx, sessionIDs, s.tokens.AccessTTL()); err != nil {
			log.ZWarn(ctx, "mark session revoked failed", err)
			return err
		}
	}
	return nil
}

// kick 踢掉用户在指定平台的连接；platforms 为空表示不踢（仅令牌失效）。
func (s *Service) kick(ctx context.Context, userID string, platforms map[int]struct{}) {
	if s.kicker == nil {
		return
	}
	for pid := range platforms {
		if err := s.kicker.Kick(ctx, userID, int32(pid)); err != nil {
			log.ZWarn(ctx, "kick user offline failed", err, "userID", userID, "platformID", pid)
		}
	}
}

func (s *Service) platformOf(session *model.AuthSession) int {
	return s.platformID(session.Platform)
}

// nowRFC 用于日志/响应中的时间格式化。
func nowRFC(t time.Time) string { return t.UTC().Format(time.RFC3339) }
