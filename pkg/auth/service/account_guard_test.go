package service

import (
	"context"
	"testing"

	"aim/aim-server/pkg/auth/account"
)

type mutableGuard struct {
	err error
}

func (g *mutableGuard) Check(context.Context, string) error { return g.err }

func TestAccountGuard_RejectsLoginBeforeTokenIssuance(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "sub-disabled-login"})
	guard := &mutableGuard{}
	svc.SetAccountGuard(guard)
	guard.err = &account.DisabledError{UserID: "u_test_user"}

	if _, err := svc.ExchangeLogto(context.Background(), "sub-disabled-login", mobileInput("android-1")); err == nil {
		t.Fatal("disabled account must not get token")
	} else if _, ok := account.IsDisabled(err); !ok {
		t.Fatalf("expected DisabledError, got %v", err)
	}
}

func TestAccountGuard_RejectsRefreshAndAuthenticateAfterDisable(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "sub-disable-later"})
	guard := &mutableGuard{}
	svc.SetAccountGuard(guard)
	ctx := context.Background()

	pair, err := svc.ExchangeLogto(ctx, "sub-disable-later", mobileInput("android-1"))
	if err != nil {
		t.Fatalf("initial login: %v", err)
	}
	if _, err := svc.Authenticate(ctx, pair.AccessToken); err != nil {
		t.Fatalf("normal access token should pass: %v", err)
	}

	guard.err = &account.DisabledError{UserID: "u_test_user"}
	// 先验证旧 Access Token 被统一账号守卫直接拒绝。
	if _, err := svc.Authenticate(ctx, pair.AccessToken); err == nil {
		t.Fatal("disabled account old access token must be rejected by Authenticate")
	} else if _, ok := account.IsDisabled(err); !ok {
		t.Fatalf("auth expected DisabledError, got %v", err)
	}
	if _, err := svc.Refresh(ctx, pair.RefreshToken, "android-1"); err == nil {
		t.Fatal("disabled account must not refresh token")
	} else if _, ok := account.IsDisabled(err); !ok {
		t.Fatalf("refresh expected DisabledError, got %v", err)
	}
	// Refresh 被拒时也会主动撤销会话，因此随后旧 Access Token 会命中会话撤销黑名单。
	if _, err := svc.Authenticate(ctx, pair.AccessToken); err == nil {
		t.Fatal("old access token must stay rejected after refresh attempt")
	}
}
