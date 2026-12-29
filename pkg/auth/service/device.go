package service

import (
	"context"
	"errors"
	"sort"

	"aim/aim-server/pkg/accountnotify"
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

// ListDeviceLoginEvents 是设备登录事件的补偿查询：返回 sinceMillis 之后其它设备
// 成功登录产生的事件（按时间升序）。实时 BusinessNotification 丢失或移动端离线时，
// 客户端轮询该接口即可补回「网页端/桌面端已登录」提示，不会漏掉登录提醒。
func (s *Service) ListDeviceLoginEvents(ctx context.Context, userID, currentDeviceID string, sinceMillis int64) ([]model.DeviceEvent, int64, error) {
	devices, err := s.store.ListDevices(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	now := s.now().UnixMilli()
	events := make([]model.DeviceEvent, 0)
	for _, d := range devices {
		if d == nil || d.DeviceID == "" || d.DeviceID == currentDeviceID ||
			d.Status != model.DeviceStatusActive || d.LastLoginAt.IsZero() {
			continue
		}
		ts := d.LastLoginAt.UnixMilli()
		if sinceMillis > 0 && ts <= sinceMillis {
			continue
		}
		events = append(events, model.DeviceEvent{
			EventID:    "login:" + d.DeviceID + ":" + itoa64(ts),
			Action:     "login",
			DeviceID:   d.DeviceID,
			DeviceType: d.DeviceType,
			DeviceName: d.DeviceName,
			Platform:   d.Platform,
			OSVersion:  d.OSVersion,
			AppVersion: d.AppVersion,
			Timestamp:  ts,
		})
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Timestamp < events[j].Timestamp })
	return events, now, nil
}

// enforceSingleDeviceLogin 保证同一用户在同一登录分组下只保留一个登录端：
//   - 移动端（android/ios）合计只允许一台；
//   - Web 端只允许一个；
//   - 桌面端只允许一台。
//
// 新登录成功前撤销同分组其它在线设备及当前设备旧会话，并按被撤销设备的实际平台踢下线，
// 确保旧端立即断开、不能继续刷新或使用 Access Token。
func (s *Service) enforceSingleDeviceLogin(ctx context.Context, userID string, keepDevice *model.Device) error {
	if keepDevice == nil {
		return ErrInvalidDeviceInput
	}
	group := loginGroup(keepDevice.DeviceType)
	devices, err := s.store.ListDevices(ctx, userID)
	if err != nil {
		return err
	}
	now := s.now()
	revokedSessions := make([]string, 0, 2)
	platforms := make(map[int]struct{})
	for _, d := range devices {
		if d == nil || d.DeviceID == keepDevice.DeviceID {
			continue
		}
		if d.Status != model.DeviceStatusActive || loginGroup(d.DeviceType) != group {
			continue
		}
		_, sessionIDs, rerr := s.store.RevokeDevice(ctx, userID, d.DeviceID, "replaced_by_new_login", now)
		if rerr != nil {
			if errors.Is(rerr, model.ErrNotFound) {
				continue
			}
			return rerr
		}
		revokedSessions = append(revokedSessions, sessionIDs...)
		platforms[s.platformIDForDevice(d)] = struct{}{}
	}
	// 同一台设备重新登录时，旧会话同样失效，只保留本次新签发的会话。
	sameDeviceSessions, err := s.store.ActiveSessionIDsByDevice(ctx, userID, keepDevice.DeviceID)
	if err != nil {
		return err
	}
	if len(sameDeviceSessions) > 0 {
		if err := s.store.RevokeSessions(ctx, sameDeviceSessions, "replaced_by_new_login", now); err != nil {
			return err
		}
		revokedSessions = append(revokedSessions, sameDeviceSessions...)
		platforms[s.platformIDForDevice(keepDevice)] = struct{}{}
	}
	if len(revokedSessions) == 0 {
		return nil
	}
	if s.revocation != nil {
		if err := s.revocation.MarkRevoked(ctx, revokedSessions, s.tokens.AccessTTL()); err != nil {
			return err
		}
	}
	s.kick(ctx, userID, platforms)
	return nil
}

// revokePreviousDeviceOwner 在同一 device_id 被新账号登录时，补做旧账号的令牌吊销与实时下线。
// 会话与 Refresh Token 已在 UpsertDevice 事务中撤销；这里把被撤销的会话写入黑名单、踢掉旧账号连接并记录安全事件。
func (s *Service) revokePreviousDeviceOwner(ctx context.Context, change *model.DeviceOwnershipChange) error {
	if change == nil || change.PreviousDevice == nil {
		return nil
	}
	prev := change.PreviousDevice
	now := s.now()
	if s.revocation != nil && len(change.RevokedSessionIDs) > 0 {
		if err := s.revocation.MarkRevoked(ctx, change.RevokedSessionIDs, s.tokens.AccessTTL()); err != nil {
			return err
		}
	}
	s.kick(ctx, prev.UserID, map[int]struct{}{s.platformIDForDevice(prev): {}})
	s.notifyDeviceEvent(prev.UserID, "revoked", prev)
	s.notifyAccountEvent(accountnotify.Event{
		EventID:    accountnotify.DeviceRevokedEventID(prev.UserID, prev.DeviceID, now),
		Type:       accountnotify.EventDeviceRevoked,
		UserID:     prev.UserID,
		DeviceID:   prev.DeviceID,
		DeviceType: prev.DeviceType,
		DeviceName: prev.DeviceName,
		Platform:   prev.Platform,
		Source:     accountnotify.SourceAuthDevic,
		OccurredAt: now,
	})
	return nil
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
	s.kick(ctx, userID, map[int]struct{}{s.platformIDForDevice(device): {}})
	s.notifyDeviceEvent(userID, "revoked", device)
	// 设备被主动退出属于账号安全事件，按一次性事件（带撤销时刻）投递给「AIM 团队」。
	s.notifyAccountEvent(accountnotify.Event{
		EventID:    accountnotify.DeviceRevokedEventID(userID, device.DeviceID, s.now()),
		Type:       accountnotify.EventDeviceRevoked,
		UserID:     userID,
		DeviceID:   device.DeviceID,
		DeviceType: device.DeviceType,
		DeviceName: device.DeviceName,
		Platform:   device.Platform,
		Source:     accountnotify.SourceAuthDevic,
		OccurredAt: s.now(),
	})
	return nil
}

// LogoutOtherDevices 撤销当前用户除 currentDeviceID 外的全部在线设备，
// 当前手机保持登录，用于「退出其他设备」。
func (s *Service) LogoutOtherDevices(ctx context.Context, userID, currentDeviceID string) (int, error) {
	devices, err := s.store.ListDevices(ctx, userID)
	if err != nil {
		return 0, err
	}
	now := s.now()
	revokedSessions := make([]string, 0)
	platforms := make(map[int]struct{})
	revokedCount := 0
	for _, d := range devices {
		if d == nil || d.DeviceID == currentDeviceID || d.Status != model.DeviceStatusActive {
			continue
		}
		revoked, sessionIDs, rerr := s.store.RevokeDevice(ctx, userID, d.DeviceID, "logout_other_devices", now)
		if rerr != nil {
			if errors.Is(rerr, model.ErrNotFound) {
				continue
			}
			return 0, rerr
		}
		revokedCount++
		revokedSessions = append(revokedSessions, sessionIDs...)
		platforms[s.platformIDForDevice(d)] = struct{}{}
		if revoked != nil {
			s.notifyDeviceEvent(userID, "revoked", revoked)
		}
	}
	if len(revokedSessions) == 0 {
		return 0, nil
	}
	if s.revocation != nil {
		if err := s.revocation.MarkRevoked(ctx, revokedSessions, s.tokens.AccessTTL()); err != nil {
			return 0, err
		}
	}
	s.kick(ctx, userID, platforms)
	return revokedCount, nil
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
			platforms[s.platformIDForDevice(d)] = struct{}{}
		}
		s.kick(ctx, userID, platforms)
	}
	return len(sessionIDs), nil
}
