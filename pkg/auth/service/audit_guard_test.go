package service

import (
	"context"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
)

// TestTokenFlagMatchesProtocolConstant 防止回退：
// 既有 controller.checkToken 只认 constant.NormalToken（0），
// 任何「flag != NormalToken」的令牌会被当成无效令牌直接从白名单删除，
// 表现为新签发的 AIM Token 无法建立 WebSocket / 调 API。
func TestTokenFlagMatchesProtocolConstant(t *testing.T) {
	if tokenFlagNormal != constant.NormalToken {
		t.Fatalf("tokenFlagNormal=%d, 必须是 constant.NormalToken=%d（InValidToken=%d）",
			tokenFlagNormal, constant.NormalToken, constant.InValidToken)
	}
}

// flagCaptureRegistry 记录写入 Redis 白名单时使用的 flag。
type flagCaptureRegistry struct {
	flags []int
}

func (f *flagCaptureRegistry) SetTokenFlagEx(_ context.Context, _ string, _ int, _ string, flag int) error {
	f.flags = append(f.flags, flag)
	return nil
}

// TestLoginWritesNormalTokenFlag 断言登录签发令牌时，白名单 flag 落的是 NormalToken。
func TestLoginWritesNormalTokenFlag(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "sub-flag"})
	capture := &flagCaptureRegistry{}
	svc.registry = capture

	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", DeviceInput{
		DeviceID:   "android-flagcase",
		DeviceType: "android",
		DeviceName: "Pixel",
		Platform:   "android",
	}); err != nil {
		t.Fatalf("ExchangeLogto: %v", err)
	}
	if len(capture.flags) != 1 {
		t.Fatalf("期望写入白名单 1 次，实际 %d 次", len(capture.flags))
	}
	if capture.flags[0] != constant.NormalToken {
		t.Fatalf("白名单 flag=%d，期望 %d", capture.flags[0], constant.NormalToken)
	}
}

// TestRefreshWritesNormalTokenFlag 刷新签发的新 Access Token 同样必须落 NormalToken。
func TestRefreshWritesNormalTokenFlag(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "sub-flag-refresh"})
	login, err := svc.ExchangeLogto(context.Background(), "logto-token", DeviceInput{
		DeviceID:   "android-flagrefresh",
		DeviceType: "android",
	})
	if err != nil {
		t.Fatalf("ExchangeLogto: %v", err)
	}
	capture := &flagCaptureRegistry{}
	svc.registry = capture
	if _, err := svc.Refresh(context.Background(), login.RefreshToken, "android-flagrefresh"); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if len(capture.flags) != 1 || capture.flags[0] != constant.NormalToken {
		t.Fatalf("刷新后白名单 flags=%v，期望 [%d]", capture.flags, constant.NormalToken)
	}
}

// TestLogoutSurfacesBlacklistFailure 撤销黑名单写失败必须报错，
// 否则「已登出」只是数据库层面的假象，Access Token 在过期前还能继续用。
func TestLogoutSurfacesBlacklistFailure(t *testing.T) {
	svc, _, rev, _, _ := newTestService(t, &stubLogto{sub: "sub-logout"})
	login, err := svc.ExchangeLogto(context.Background(), "logto-token", DeviceInput{
		DeviceID:   "android-logoutfail",
		DeviceType: "android",
	})
	if err != nil {
		t.Fatalf("ExchangeLogto: %v", err)
	}
	rev.errs = true
	if err := svc.Logout(context.Background(), login.UserID, login.SessionID, svc.platformID("android")); err == nil {
		t.Fatal("黑名单写入失败时 Logout 必须返回错误")
	}
}

// TestLogoutAllSurfacesBlacklistFailure 同上，覆盖一处退出全部设备。
func TestLogoutAllSurfacesBlacklistFailure(t *testing.T) {
	svc, _, rev, _, _ := newTestService(t, &stubLogto{sub: "sub-logoutall"})
	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", DeviceInput{
		DeviceID:   "android-logoutall",
		DeviceType: "android",
	}); err != nil {
		t.Fatalf("ExchangeLogto: %v", err)
	}
	rev.errs = true
	if _, err := svc.LogoutAll(context.Background(), "u_test_user"); err == nil {
		t.Fatal("黑名单写入失败时 LogoutAll 必须返回错误")
	}
}
