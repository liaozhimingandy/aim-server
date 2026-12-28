package officialaccount

import (
	"testing"
	"time"
)

func TestAuthorizeRoleMatrix(t *testing.T) {
	caps := DefaultCapabilities(CategoryPlatform)
	cases := []struct {
		role Role
		perm Permission
		ok   bool
	}{
		{RoleOwner, PermOwnerTransfer, true},
		{RoleAdmin, PermMemberManage, true},
		{RoleAdmin, PermOwnerTransfer, false}, // 非 Owner 不能转让所有权
		{RoleEditor, PermPostWrite, true},
		{RoleEditor, PermBroadcastSend, false}, // Editor 不承担广播
		{RoleOperator, PermBroadcastSend, true},
		{RoleOperator, PermPostWrite, false},
		{RoleAnalyst, PermAnalyticsRead, true},
		{RoleAnalyst, PermPostWrite, false},
		{RoleAnalyst, PermMessageReply, false},
	}
	for _, tc := range cases {
		err := Authorize(StatusActive, tc.role, true, caps, tc.perm)
		if tc.ok && err != nil {
			t.Fatalf("%s should be allowed %s, got %v", tc.role, tc.perm, err)
		}
		if !tc.ok && err == nil {
			t.Fatalf("%s must not be allowed %s", tc.role, tc.perm)
		}
	}
}

func TestAuthorizeRejectsDisabledAndRevoked(t *testing.T) {
	caps := DefaultCapabilities(CategoryPlatform)
	if err := Authorize(StatusDisabled, RoleOwner, true, caps, PermAccountRead); err == nil {
		t.Fatal("disabled account must be rejected")
	}
	if err := Authorize(StatusActive, RoleOwner, false, caps, PermAccountRead); err == nil {
		t.Fatal("revoked member must be rejected")
	}
}

func TestAuthorizeCapabilityGate(t *testing.T) {
	// MEDIA 类别没有广播能力：不能因为类别是 MEDIA 就自动放开广播。
	caps := DefaultCapabilities(CategoryMedia)
	caps[CapBroadcast] = false
	err := Authorize(StatusActive, RoleOwner, true, caps, PermBroadcastSend)
	de, ok := AsError(err)
	if !ok || de.Code != CodeCapabilityDenied {
		t.Fatalf("expected capability_denied, got %v", err)
	}
	// 关闭能力不应影响不受能力约束的权限
	if err := Authorize(StatusActive, RoleOwner, true, caps, PermMemberManage); err != nil {
		t.Fatalf("member.manage should not depend on broadcast capability: %v", err)
	}
}

func TestVerifyTransitions(t *testing.T) {
	if err := CheckTransitionVerify(VerifyUnverified, VerifyPending); err != nil {
		t.Fatal(err)
	}
	if err := CheckTransitionVerify(VerifyPending, VerifyVerified); err != nil {
		t.Fatal(err)
	}
	if err := CheckTransitionVerify(VerifyUnverified, VerifyVerified); err == nil {
		t.Fatal("cannot verify without submitting")
	}
	if err := CheckTransitionVerify(VerifyRejected, VerifyPending); err != nil {
		t.Fatalf("rejected account must be able to re-apply: %v", err)
	}
	if err := CheckTransitionVerify(VerifyVerified, VerifyPending); err == nil {
		t.Fatal("verified account must not jump back to PENDING")
	}
}

func TestIsVerifiedRespectsExpiry(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	if IsVerified(VerifyVerified, &past, time.Now()) {
		t.Fatal("expired verification must not count as verified")
	}
	if !IsVerified(VerifyVerified, &future, time.Now()) {
		t.Fatal("valid verification should count")
	}
	if IsVerified(VerifyRevoked, nil, time.Now()) {
		t.Fatal("revoked must not count")
	}
}

func TestUsernameRules(t *testing.T) {
	if _, err := ValidateUsername("AIM_Team"); err == nil {
		t.Fatal("reserved username must be rejected even with different case")
	}
	if _, err := ValidateUsername("u_abc"); err == nil {
		t.Fatal("u_ prefix must be rejected to avoid colliding with user_id format")
	}
	if _, err := ValidateUsername("ab"); err == nil {
		t.Fatal("too short must be rejected")
	}
	got, err := ValidateUsername("  Acme.CN  ")
	if err != nil || got != "acme.cn" {
		t.Fatalf("normalize failed: %q %v", got, err)
	}
}

func TestNotifyPolicy(t *testing.T) {
	p := NormalizeNotifyPolicy(map[string]bool{"marketing": true, "unknown": true})
	if !p["marketing"] || !p["post"] {
		t.Fatalf("normalize lost keys: %v", p)
	}
	if _, ok := p["unknown"]; ok {
		t.Fatal("unknown key must be dropped")
	}
	// 营销关闭不能屏蔽安全公告
	off := map[string]bool{"marketing": false, "announcement": false}
	if !ShouldNotify(off, "announcement") {
		t.Fatal("announcement must bypass marketing preference")
	}
	if ShouldNotify(off, "marketing") {
		t.Fatal("marketing should be suppressed")
	}
	if got := BroadcastNotifyKey("ACTIVITY"); got != "activity" {
		t.Fatalf("unexpected notify key %s", got)
	}
}

func TestPaginationClamp(t *testing.T) {
	if p, s := NormalizePagination(0, 0); p != 1 || s != defaultPageSize {
		t.Fatalf("unexpected defaults %d %d", p, s)
	}
	if _, s := NormalizePagination(1, 1000); s != maxPageSize {
		t.Fatalf("page size must clamp to %d, got %d", maxPageSize, s)
	}
}