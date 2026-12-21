package service

import (
	"context"
	"errors"

	"aim/aim-server/pkg/common/storage/model"
)

// DeviceView 是设备管理接口的返回视图。
// 注意：不返回 device 内部主键，也不返回 account_id，避免把内部标识暴露给客户端。
type DeviceView struct {
	DeviceID     string
	DeviceType   string
	DeviceName   string
	Platform     string
	OSVersion    string
	AppVersion   string
	Status       string
	IsCurrent    bool
	FirstLoginAt string
	LastLoginAt  string
	LastActiveAt string
}

// ListDevices 列出当前用户的全部设备，并标记出调用方所在设备。
func (s *Service) ListDevices(ctx context.Context, userID, currentDeviceID string) ([]DeviceView, error) {
	devices, err := s.store.ListDevices(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]DeviceView, 0, len(devices))
	for _, d := range devices {
		out = append(out, DeviceView{
			DeviceID:     d.DeviceID,
			DeviceType:   d.DeviceType,
			DeviceName:   d.DeviceName,
			Platform:     d.Platform,
			OSVersion:    d.OSVersion,
			AppVersion:   d.AppVersion,
			Status:       d.Status,
			IsCurrent:    d.DeviceID == currentDeviceID,
			FirstLoginAt: nowRFC(d.FirstLoginAt),
			LastLoginAt:  nowRFC(d.LastLoginAt),
			LastActiveAt: nowRFC(d.LastActiveAt),
		})
	}
	return out, nil
}

// RevokeDevice 撤销指定设备：撤销其全部会话、失效 Refresh Token、关闭对应 WebSocket。
// 撤销后该设备再连 WS 会在 ParseToken 阶段被拒绝（会话已进撤销黑名单）。
func (s *Service) RevokeDevice(ctx context.Context, userID, deviceID, reason string) error {
	if deviceID == "" {
		return ErrDeviceNotFound
	}
	if reason == "" {
		reason = "user_revoked"
	}
	device, sessionIDs, err := s.store.RevokeDevice(ctx, userID, deviceID, reason, s.now())
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return ErrDeviceNotFound
		}
		return err
	}
	if s.revocation != nil && len(sessionIDs) > 0 {
		if err := s.revocation.MarkRevoked(ctx, sessionIDs, s.tokens.AccessTTL()); err != nil {
			// 黑名单失败必须暴露出来：否则「已撤销」只是数据库层面的假象。
			return err
		}
	}
	s.kick(ctx, userID, map[int]struct{}{s.platformID(device.DeviceType): {}})
	return nil
}

// Logout 只撤销当前会话，不影响同账号其它设备。
func (s *Service) Logout(ctx context.Context, userID, sessionID string, platformID int) error {
	if err := s.revokeSessions(ctx, []string{sessionID}, "logout", nil); err != nil {
		return err
	}
	s.kick(ctx, userID, map[int]struct{}{platformID: {}})
	return nil
}

// LogoutAll 撤销该用户全部有效会话（默认全撤）。
func (s *Service) LogoutAll(ctx context.Context, userID string) (int, error) {
	sessionIDs, err := s.store.ActiveSessionIDsByUser(ctx, userID)
	if err != nil {
		return 0, err
	}
	if err := s.revokeSessions(ctx, sessionIDs, "logout_all", nil); err != nil {
		return 0, err
	}
	// 用户的设备号可能分布在多个平台，逐个平台踢下线。
	devices, derr := s.store.ListDevices(ctx, userID)
	if derr == nil {
		platforms := make(map[int]struct{})
		for _, d := range devices {
			platforms[s.platformID(d.DeviceType)] = struct{}{}
		}
		s.kick(ctx, userID, platforms)
	}
	return len(sessionIDs), nil
}
