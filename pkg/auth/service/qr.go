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

// QRCreateResult 是 /auth/qr/create 的返回。
type QRCreateResult struct {
	QRLoginID    string
	QRCode       string
	Ticket       string
	PollSecret   string
	ExpiresIn    int
	PollInterval int
}

// QRScanInfo 是移动端扫码后展示给用户的「目标设备」信息。
type QRScanInfo struct {
	QRLoginID  string
	Status     string
	DeviceType string
	DeviceName string
	Platform   string
	IP         string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// QRPollResult 是 /auth/qr/poll 的返回。
type QRPollResult struct {
	Status  string
	Message string
	// 只有 COMPLETED 时才带上 AIM 令牌，且只能取到一次。
	Login *LoginResult
}

// 轮询限流：同一二维码在窗口内最多 N 次，避免被拿来刷接口。
const (
	pollWindow = 10 * time.Second
	pollLimit  = 8
)

// CreateQR 创建扫码登录会话。由 Web/Desktop 调用，不需要登录态。
// 注意：Web/Desktop 永远拿不到 Logto 的授权，只能走这条路径。
func (s *Service) CreateQR(ctx context.Context, in DeviceInput, ip, ua string) (*QRCreateResult, error) {
	in.DeviceType = strings.ToLower(strings.TrimSpace(in.DeviceType))
	switch in.DeviceType {
	case model.DeviceTypeWeb, model.DeviceTypeDesktop:
	case "":
		in.DeviceType = model.DeviceTypeWeb
	default:
		// 移动端不需要扫码登录；这里直接拒绝，避免出现"手机扫自己"的畸形流程。
		return nil, ErrInvalidDeviceInput
	}
	if in.DeviceID == "" {
		in.DeviceID = "web-" + newID()[:16]
	}
	if !validDeviceID(in.DeviceID) {
		return nil, ErrInvalidDeviceInput
	}

	ticket, err := aimtoken.RandomToken(32)
	if err != nil {
		return nil, err
	}
	pollSecret, err := aimtoken.RandomToken(32)
	if err != nil {
		return nil, err
	}
	qrLoginID := newID()
	expiresAt := s.now().Add(s.cfg.QRExpire)
	if err := s.store.CreateQRLogin(ctx, &model.QRLogin{
		QRLoginID:      qrLoginID,
		Ticket:         ticket,
		PollSecretHash: aimtoken.HashToken(pollSecret),
		DeviceID:       in.DeviceID,
		DeviceType:     in.DeviceType,
		DeviceName:     in.DeviceName,
		Platform:       in.Platform,
		OSVersion:      in.OSVersion,
		AppVersion:     in.AppVersion,
		IP:             ip,
		ClientUA:       truncateUA(ua),
		ExpiresAt:      expiresAt,
	}); err != nil {
		return nil, err
	}
	return &QRCreateResult{
		QRLoginID:    qrLoginID,
		QRCode:       s.cfg.LoginQRTicketPrefix + "?ticket=" + ticket,
		Ticket:       ticket,
		PollSecret:   pollSecret,
		ExpiresIn:    int(s.cfg.QRExpire / time.Second),
		PollInterval: int(s.cfg.QRPollInterval / time.Millisecond),
	}, nil
}

// ScanQR 移动端扫码：WAITING → SCANNED，只返回目标设备信息，不自动登录。
func (s *Service) ScanQR(ctx context.Context, userID, rawTicket string) (*QRScanInfo, error) {
	if err := s.checkAccount(ctx, userID); err != nil {
		return nil, err
	}
	ticket := extractTicket(rawTicket)
	if ticket == "" {
		return nil, ErrQRNotFound
	}
	rec, err := s.store.TakeQRLoginByTicket(ctx, ticket)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return nil, ErrQRNotFound
		}
		return nil, err
	}
	if rec.ExpiresAt.Before(s.now()) {
		return nil, ErrQRNotFound
	}
	if rec.DeviceType != model.DeviceTypeWeb && rec.DeviceType != model.DeviceTypeDesktop {
		return nil, ErrQRState
	}
	updated, err := s.store.MarkQRScanned(ctx, rec.QRLoginID, userID)
	if err != nil {
		if errors.Is(err, model.ErrStateConflict) {
			// 已被扫过 / 已过期 / 已取消：保持状态机语义，明确告诉客户端。
			return nil, ErrQRState
		}
		return nil, err
	}
	return &QRScanInfo{
		QRLoginID:  updated.QRLoginID,
		Status:     updated.Status,
		DeviceType: updated.DeviceType,
		DeviceName: updated.DeviceName,
		Platform:   updated.Platform,
		IP:         updated.IP,
		CreatedAt:  updated.CreatedAt,
		ExpiresAt:  updated.ExpiresAt,
	}, nil
}

// ConfirmQR 移动端确认/拒绝。状态必须是 SCANNED，且扫码人与确认人必须是同一用户（SQL 里同时校验）。
func (s *Service) ConfirmQR(ctx context.Context, userID, qrLoginID string, approve bool) (string, error) {
	if err := s.checkAccount(ctx, userID); err != nil {
		return "", err
	}
	if qrLoginID == "" {
		return "", ErrQRNotFound
	}
	rec, err := s.store.TakeQRLogin(ctx, qrLoginID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return "", ErrQRNotFound
		}
		return "", err
	}
	if rec.UserID != "" && rec.UserID != userID {
		return "", ErrQRForbidden
	}
	if approve {
		updated, err := s.store.MarkQRConfirmed(ctx, qrLoginID, userID)
		if err != nil {
			return "", mapQRStateErr(err)
		}
		return updated.Status, nil
	}
	updated, err := s.store.MarkQRRejected(ctx, qrLoginID, userID)
	if err != nil {
		return "", mapQRStateErr(err)
	}
	return updated.Status, nil
}

// PollQR 轮询扫码结果。CONFIRMED 时原子领取并签发 AIM 令牌，只能成功一次。
func (s *Service) PollQR(ctx context.Context, qrLoginID, pollSecret string) (*QRPollResult, error) {
	if qrLoginID == "" || pollSecret == "" {
		return nil, ErrQRNotFound
	}
	if !s.allowPoll(qrLoginID) {
		return nil, ErrTooManyPolls
	}
	rec, err := s.store.TakeQRLogin(ctx, qrLoginID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return nil, ErrQRNotFound
		}
		return nil, err
	}
	if aimtoken.HashToken(pollSecret) != rec.PollSecretHash {
		return nil, ErrPollSecretInvalid
	}
	if rec.ExpiresAt.Before(s.now()) && rec.Status != model.QRStatusCompleted {
		return nil, ErrQRNotFound
	}

	switch rec.Status {
	case model.QRStatusWaiting:
		return &QRPollResult{Status: rec.Status, Message: "等待移动端扫码"}, nil
	case model.QRStatusScanned:
		return &QRPollResult{Status: rec.Status, Message: "已扫码，等待移动端确认"}, nil
	case model.QRStatusRejected:
		return &QRPollResult{Status: rec.Status, Message: "移动端已拒绝登录"}, nil
	case model.QRStatusCancelled:
		return &QRPollResult{Status: rec.Status, Message: "登录已取消"}, nil
	case model.QRStatusExpired:
		return &QRPollResult{Status: rec.Status, Message: "二维码已过期，请刷新"}, nil
	case model.QRStatusCompleted:
		// 已完成：不再下发令牌（只能领一次）。
		return nil, ErrQRAlreadyClaimed
	case model.QRStatusConfirmed:
		return s.claimQR(ctx, rec)
	default:
		return nil, ErrQRState
	}
}

// claimQR 把 CONFIRMED 推进到 COMPLETED 并下发令牌。
func (s *Service) claimQR(ctx context.Context, rec *model.QRLogin) (*QRPollResult, error) {
	if err := s.checkAccount(ctx, rec.UserID); err != nil {
		return nil, err
	}
	// 先建/复用 web|desktop 设备，再抢占 Redis 状态，最后落库（顺序保证失败时不会重复发令牌）。
	// 注意：被用户剔除过的 Web 设备下一次扫码仍需复用同一条记录并恢复 active，
	// 所以这里统一走 UpsertDevice，而不是 TakeDevice 命中后跳过更新。
	device, ownership, err := s.store.UpsertDevice(ctx, newID(), &model.Device{
		UserID:     rec.UserID,
		DeviceID:   rec.DeviceID,
		DeviceType: rec.DeviceType,
		DeviceName: rec.DeviceName,
		Platform:   rec.Platform,
		OSVersion:  rec.OSVersion,
		AppVersion: rec.AppVersion,
	})
	if err != nil {
		return nil, err
	}
	// 设备从旧账号切换到扫码账号：旧账号的会话/Refresh Token 已撤销，立即吊销缓存并踢下线。
	if err := s.revokePreviousDeviceOwner(ctx, ownership); err != nil {
		return nil, err
	}

	sessionID := newID()
	claimed, err := s.store.ClaimQRLogin(ctx, rec.QRLoginID, sessionID)
	if err != nil {
		if errors.Is(err, model.ErrStateConflict) {
			return nil, ErrQRAlreadyClaimed
		}
		return nil, err
	}
	// 同一登录分组（移动端/Web/桌面端）只允许一个登录端：新 Web/桌面端登录时踢掉旧的同组端。
	if err := s.enforceSingleDeviceLogin(ctx, rec.UserID, device); err != nil {
		return nil, err
	}
	pair, err := s.issueSessionFixed(ctx, rec.UserID, device, sessionID)
	if err != nil {
		return nil, err
	}
	nickname, faceURL, _ := s.store.TakeUser(ctx, rec.UserID)
	pair.Nickname, pair.FaceURL = nickname, faceURL
	log.CInfo(ctx, "qr login completed", "userID", rec.UserID, "deviceID", claimed.DeviceID, "status", claimed.Status)
	// 网页端登录完成后立即通知同账号的移动端（微信式「网页端已登录」提示 + 可退出该端）。
	s.notifyDeviceEvent(rec.UserID, "login", device)
	return &QRPollResult{
		Status: claimed.Status,
		Login:  &LoginResult{TokenPair: *pair, Platform: rec.DeviceType},
	}, nil
}

// issueSessionFixed 用调用方指定的 sessionID 建立会话并签发令牌（扫码领取时使用）。
func (s *Service) issueSessionFixed(ctx context.Context, userID string, device *model.Device, sessionID string) (*TokenPair, error) {
	if err := s.checkAccount(ctx, userID); err != nil {
		return nil, err
	}
	refreshExpire := s.now().Add(s.tokens.RefreshTTL())
	if err := s.store.CreateSession(ctx, &model.AuthSession{
		ID:        sessionID,
		UserID:    userID,
		DeviceID:  device.DeviceID,
		Platform:  device.DeviceType,
		ExpiresAt: refreshExpire,
	}); err != nil {
		return nil, err
	}
	return s.mint(ctx, userID, device.DeviceID, sessionID, s.platformIDForDevice(device))
}

// CancelQR 取消扫码登录（浏览器关闭页面时调用）。
func (s *Service) CancelQR(ctx context.Context, qrLoginID, pollSecret string) (string, error) {
	rec, err := s.store.TakeQRLogin(ctx, qrLoginID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return "", ErrQRNotFound
		}
		return "", err
	}
	if aimtoken.HashToken(pollSecret) != rec.PollSecretHash {
		return "", ErrPollSecretInvalid
	}
	if rec.Status == model.QRStatusCompleted {
		return "", ErrQRAlreadyClaimed
	}
	updated, err := s.store.MarkQRCancelled(ctx, qrLoginID)
	if err != nil {
		return "", mapQRStateErr(err)
	}
	return updated.Status, nil
}

func mapQRStateErr(err error) error {
	if errors.Is(err, model.ErrStateConflict) || errors.Is(err, model.ErrNotFound) {
		return ErrQRState
	}
	return err
}

// allowPoll 简单的滑窗限流：每个 qr_login_id 在 pollWindow 内最多 pollLimit 次。
func (s *Service) allowPoll(qrLoginID string) bool {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	now := s.now()
	b, ok := s.pollCount[qrLoginID]
	if !ok || now.After(b.reset) {
		s.pollCount[qrLoginID] = &pollBucket{count: 1, reset: now.Add(pollWindow)}
		return true
	}
	b.count++
	if b.count > pollLimit {
		return false
	}
	// 顺手清理过期桶，避免长期运行后 map 无限增长。
	if len(s.pollCount) > 4096 {
		for k, v := range s.pollCount {
			if now.After(v.reset) {
				delete(s.pollCount, k)
			}
		}
	}
	return true
}

// extractTicket 同时接受 "aim://login?ticket=xxx" 与裸 ticket，避免客户端格式细节影响协议。
func extractTicket(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if i := strings.Index(raw, "ticket="); i >= 0 {
		t := raw[i+len("ticket="):]
		if j := strings.IndexAny(t, "&#"); j >= 0 {
			t = t[:j]
		}
		return strings.TrimSpace(t)
	}
	return raw
}

func truncateUA(ua string) string {
	if len(ua) > 256 {
		return ua[:256]
	}
	return ua
}
