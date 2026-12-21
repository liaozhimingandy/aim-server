package aimtoken

import (
	"testing"
	"time"

	"github.com/aim-im/aim-tools/tokenverify"
	"github.com/golang-jwt/jwt/v4"
)

const compatSecret = "compat-test-secret"

// 既有链路（msggateway / API 中间件 / rpc-auth）用的是 tokenverify.GetClaimFromToken。
// 这里用同一函数验证两类令牌，证明 Claims 结构体新增字段没有破坏任何一侧。

// TestLegacyTokenStillVerifiedByLegacyVerifier 原有令牌（BuildClaims 生成）行为完全不变。
func TestLegacyTokenStillVerifiedByLegacyVerifier(t *testing.T) {
	legacy := tokenverify.BuildClaims("u_legacy", 2, 1) // ttl=1 → 1 天
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, legacy).SignedString([]byte(compatSecret))
	if err != nil {
		t.Fatalf("sign legacy token: %v", err)
	}
	claims, err := tokenverify.GetClaimFromToken(raw, func(*jwt.Token) (any, error) {
		return []byte(compatSecret), nil
	})
	if err != nil {
		t.Fatalf("legacy token rejected: %v", err)
	}
	if claims.UserID != "u_legacy" || claims.PlatformID != 2 {
		t.Fatalf("legacy claims 解析错误: userID=%q platformID=%d", claims.UserID, claims.PlatformID)
	}
	if claims.SessionID != "" || claims.DeviceID != "" {
		t.Fatalf("历史令牌没有会话声明，应解析为空: session=%q device=%q", claims.SessionID, claims.DeviceID)
	}
}

// TestNewTokenAcceptedByLegacyVerifier 新签发令牌能被既有校验器识别身份，
// 因此 IM 的 RPC/WS/HTTP 不需改动就能认识 Logto 链路的令牌。
func TestNewTokenAcceptedByLegacyVerifier(t *testing.T) {
	signer, err := NewSigner(compatSecret, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	raw, exp, err := signer.IssueAccess("u_new", 2, "android-compat", "sess-compat")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if time.Until(exp) <= 0 {
		t.Fatalf("exp 应晚于当前时间: %v", exp)
	}
	claims, err := tokenverify.GetClaimFromToken(raw, func(*jwt.Token) (any, error) {
		return []byte(compatSecret), nil
	})
	if err != nil {
		t.Fatalf("new token rejected by legacy verifier: %v", err)
	}
	if claims.UserID != "u_new" || claims.PlatformID != 2 {
		t.Fatalf("身份声明解析错误: userID=%q platformID=%d", claims.UserID, claims.PlatformID)
	}
	if claims.DeviceID != "android-compat" || claims.SessionID != "sess-compat" {
		t.Fatalf("扩展声明丢失: device=%q session=%q", claims.DeviceID, claims.SessionID)
	}
}

// TestTamperedTokenRejected 篡改签名仍被拒绝（安全边界没被放宽）。
func TestTamperedTokenRejected(t *testing.T) {
	signer, _ := NewSigner(compatSecret, time.Hour, time.Hour)
	raw, _, err := signer.IssueAccess("u_new", 2, "d", "s")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	tampered := raw[:len(raw)-2] + "xx"
	if _, err := signer.ParseAccess(tampered); err == nil {
		t.Fatal("篡改后的令牌必须被拒绝")
	}
}
