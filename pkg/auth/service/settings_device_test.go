package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

func TestUserSettingsRoundTripAndValidation(t *testing.T) {
	svc, store, _, _, _ := newTestService(t, &stubLogto{sub: "logto-settings"})
	uid := "u_test_user"
	store.profiles[uid] = [2]string{"Tester", ""}
	store.users["logto-settings"] = uid

	res, err := svc.GetUserSettings(context.Background(), uid)
	if err != nil {
		t.Fatalf("get empty settings: %v", err)
	}
	if res.UpdatedAt != 0 || len(res.Values) != 0 {
		t.Fatalf("expected empty settings, got %+v", res)
	}

	saved, err := svc.SaveUserSettings(context.Background(), uid, map[string]any{
		"theme_mode":            "dark",
		"notifications_enabled": false,
		"font_scale":            float64(1.1),
	})
	if err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if saved.UpdatedAt <= 0 || saved.Values["theme_mode"] != "dark" {
		t.Fatalf("unexpected saved doc: %+v", saved)
	}
	loaded, err := svc.GetUserSettings(context.Background(), uid)
	if err != nil {
		t.Fatalf("get saved settings: %v", err)
	}
	if loaded.UpdatedAt != saved.UpdatedAt || loaded.Values["theme_mode"] != "dark" {
		t.Fatalf("settings not persisted: %+v", loaded)
	}

	// 超过 16KB 限制必须拒绝，避免把 ex 当对象存储滥用。
	tooBig := map[string]any{"blob": strings.Repeat("x", MaxUserSettingsBytes+1)}
	if _, err := svc.SaveUserSettings(context.Background(), uid, tooBig); err == nil {
		t.Fatalf("expected oversized settings to be rejected")
	}
}

func TestDeviceLoginEventsCompensation(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-device-events"})
	ctx := context.Background()
	login, err := svc.ExchangeLogto(ctx, "logto-device-events", mobileInput("android-1"))
	if err != nil {
		t.Fatalf("exchange mobile login: %v", err)
	}
	uid := login.UserID

	created, err := svc.CreateQR(ctx, webInput("web-device-1"), "127.0.0.1", "ua")
	if err != nil {
		t.Fatalf("create qr: %v", err)
	}
	if _, err := svc.ScanQR(ctx, uid, created.QRCode); err != nil {
		t.Fatalf("scan qr: %v", err)
	}
	if _, err := svc.ConfirmQR(ctx, uid, created.QRLoginID, true); err != nil {
		t.Fatalf("confirm qr: %v", err)
	}
	if _, err := svc.PollQR(ctx, created.QRLoginID, created.PollSecret); err != nil {
		t.Fatalf("poll qr: %v", err)
	}

	events, serverTime, err := svc.ListDeviceLoginEvents(ctx, uid, "android-1", 0)
	if err != nil {
		t.Fatalf("list login events: %v", err)
	}
	if len(events) != 1 || events[0].DeviceID != "web-device-1" || events[0].Action != "login" || events[0].EventID == "" {
		t.Fatalf("unexpected compensation events: %+v", events)
	}
	if serverTime <= 0 || events[0].Timestamp <= 0 {
		t.Fatalf("invalid timestamps: server=%d event=%d", serverTime, events[0].Timestamp)
	}
	// 游标推进后不应重复返回同一登录事件。
	again, _, err := svc.ListDeviceLoginEvents(ctx, uid, "android-1", events[0].Timestamp)
	if err != nil || len(again) != 0 {
		t.Fatalf("expected no events after cursor, got %+v err=%v", again, err)
	}
	// 当前设备把自己排除，但其它在线设备（android-1）仍作为登录事件返回。
	self, _, _ := svc.ListDeviceLoginEvents(ctx, uid, "web-device-1", 0)
	if len(self) != 1 || self[0].DeviceID != "android-1" {
		t.Fatalf("current device should be excluded while other device kept, got %+v", self)
	}
	// 被撤销的 Web 设备不应再作为补偿事件返回。
	if err := svc.RevokeDevice(ctx, uid, "web-device-1", "user_revoked"); err != nil {
		t.Fatalf("revoke web device: %v", err)
	}
	afterRevoke, _, err := svc.ListDeviceLoginEvents(ctx, uid, "android-1", 0)
	if err != nil || len(afterRevoke) != 0 {
		t.Fatalf("revoked device should not produce login event, got %+v err=%v", afterRevoke, err)
	}
}

func TestQRClaimReactivatesRevokedWebDevice(t *testing.T) {
	svc, store, _, _, _ := newTestService(t, &stubLogto{sub: "logto-qr"})
	ctx := context.Background()
	login, err := svc.ExchangeLogto(ctx, "logto-qr", mobileInput("android-1"))
	if err != nil {
		t.Fatalf("exchange mobile login: %v", err)
	}
	uid := login.UserID

	claimOnce := func() {
		t.Helper()
		created, err := svc.CreateQR(ctx, webInput("web-device-1"), "127.0.0.1", "ua")
		if err != nil {
			t.Fatalf("create qr: %v", err)
		}
		if _, err := svc.ScanQR(ctx, uid, created.QRCode); err != nil {
			t.Fatalf("scan qr: %v", err)
		}
		if _, err := svc.ConfirmQR(ctx, uid, created.QRLoginID, true); err != nil {
			t.Fatalf("confirm qr: %v", err)
		}
		polled, err := svc.PollQR(ctx, created.QRLoginID, created.PollSecret)
		if err != nil || polled.Login == nil {
			t.Fatalf("poll qr: %v %+v", err, polled)
		}
	}

	claimOnce()
	dev, err := store.TakeDevice(ctx, "web-device-1")
	if err != nil {
		t.Fatalf("take web device: %v", err)
	}
	if dev.Status != model.DeviceStatusActive {
		t.Fatalf("expected fresh web device active, got %s", dev.Status)
	}
	firstLoginAt := dev.LastLoginAt
	time.Sleep(5 * time.Millisecond)

	if err := svc.RevokeDevice(ctx, uid, "web-device-1", "user_revoked"); err != nil {
		t.Fatalf("revoke web device: %v", err)
	}
	revoked, _ := store.TakeDevice(ctx, "web-device-1")
	if revoked.Status != model.DeviceStatusRevoked {
		t.Fatalf("expected revoked, got %s", revoked.Status)
	}

	claimOnce()
	again, err := store.TakeDevice(ctx, "web-device-1")
	if err != nil {
		t.Fatalf("take web device after relogin: %v", err)
	}
	if again.Status != model.DeviceStatusActive {
		t.Fatalf("expected re-login to reactivate web device, got %s", again.Status)
	}
	if !again.LastLoginAt.After(firstLoginAt) {
		t.Fatalf("expected last_login_at refreshed, before=%v after=%v", firstLoginAt, again.LastLoginAt)
	}
}
