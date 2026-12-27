package logto

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"
)

// testIssuer 起一个本地 OIDC 提供方（Discovery + JWKS），只用于验证校验逻辑本身。
// 真实部署的 issuer 由配置提供，测试用 localhost 代替域名，避免把网络依赖引入单测。
type testIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string
	// rotate 后 auth_endpoint 会返回另一把公钥，用于验证密钥轮换。
	rotate *rsa.PrivateKey
	// broken 为 true 时 JWKS 返回 500，用于验证「Logto 不可用时安全失败」。
	broken bool
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	ti := &testIssuer{key: key, kid: "test-kid-1"}
	mux := http.NewServeMux()
	mux.HandleFunc("/oidc/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                   ti.server.URL + "/oidc",
			"authorization_endpoint":   ti.server.URL + "/oidc/auth",
			"token_endpoint":           ti.server.URL + "/oidc/token",
			"userinfo_endpoint":        ti.server.URL + "/oidc/me",
			"jwks_uri":                 ti.server.URL + "/oidc/jwks",
			"end_session_endpoint":     ti.server.URL + "/oidc/session/end",
			"code_challenge_methods":   []string{"S256"},
			"id_token_signing_algs":    []string{"RS256"},
			"response_modes_supported": []string{"query"},
		})
	})
	mux.HandleFunc("/oidc/jwks", func(w http.ResponseWriter, r *http.Request) {
		if ti.broken {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		keys := []map[string]any{jwkOf(ti.key, ti.kid)}
		if ti.rotate != nil {
			keys = append(keys, jwkOf(ti.rotate, "test-kid-2"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	mux.HandleFunc("/oidc/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer opaque-token-good" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "opaque-sub", "aud": "tgepy9wjp0tufuwnkl4o7"})
	})
	ti.server = httptest.NewServer(mux)
	t.Cleanup(ti.server.Close)
	return ti
}

func jwkOf(key *rsa.PrivateKey, kid string) map[string]any {
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"alg": "RS256",
		"use": "sig",
		"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}
}

func (ti *testIssuer) newClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	if cfg.Issuer == "" {
		cfg.Issuer = ti.server.URL + "/oidc"
	}
	cfg.AllowInsecureIssuer = true
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func (ti *testIssuer) sign(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims, method jwt.SigningMethod) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return s
}

func baseClaims(issuer string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss":       issuer,
		"sub":       "logto-user-sub",
		"aud":       "tgepy9wjp0tufuwnkl4o7",
		"client_id": "tgepy9wjp0tufuwnkl4o7",
		"exp":       now.Add(10 * time.Minute).Unix(),
		"iat":       now.Add(-time.Minute).Unix(),
	}
}

func TestVerifyValidJWT(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{ClientID: "tgepy9wjp0tufuwnkl4o7", Audiences: []string{"tgepy9wjp0tufuwnkl4o7"}, RequireAudience: true})
	token := ti.sign(t, ti.key, ti.kid, baseClaims(ti.server.URL+"/oidc"), jwt.SigningMethodRS256)
	id, err := c.VerifyAccessToken(context.Background(), token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if id.Subject != "logto-user-sub" || id.TokenType != "jwt" {
		t.Fatalf("identity = %+v", id)
	}
}

func TestVerifyRejectsAlgNone(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{})
	claims := baseClaims(ti.server.URL + "/oidc")
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, claims)
	tok.Header["kid"] = ti.kid
	raw, err := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("sign none: %v", err)
	}
	if _, err := c.VerifyAccessToken(context.Background(), raw); err == nil {
		t.Fatal("alg=none must be rejected")
	}
}

func TestVerifyRejectsHMACWithPublicKey(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{})
	// alg 混淆攻击：攻击者用任意对称密钥签 HS256，并声明 kid 为 Logto 的公钥 id。
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, baseClaims(ti.server.URL+"/oidc"))
	tok.Header["kid"] = ti.kid
	raw, err := tok.SignedString([]byte("attacker-chosen-hmac-secret"))
	if err != nil {
		t.Fatalf("sign hs256: %v", err)
	}
	if _, err := c.VerifyAccessToken(context.Background(), raw); err == nil {
		t.Fatal("HS256 token must be rejected")
	}
}

func TestVerifyRejectsExpiredAndWrongIssuerAndWrongAudience(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{Audiences: []string{"aim-api"}, RequireAudience: true})

	expired := baseClaims(ti.server.URL + "/oidc")
	expired["exp"] = time.Now().Add(-10 * time.Minute).Unix()
	if _, err := c.VerifyAccessToken(context.Background(), ti.sign(t, ti.key, ti.kid, expired, jwt.SigningMethodRS256)); err == nil {
		t.Fatal("expired token must be rejected")
	}

	wrongIss := baseClaims("https://evil.example.com/oidc")
	if _, err := c.VerifyAccessToken(context.Background(), ti.sign(t, ti.key, ti.kid, wrongIss, jwt.SigningMethodRS256)); err == nil {
		t.Fatal("wrong issuer must be rejected")
	}

	wrongAud := baseClaims(ti.server.URL + "/oidc")
	wrongAud["aud"] = "some-other-api"
	if _, err := c.VerifyAccessToken(context.Background(), ti.sign(t, ti.key, ti.kid, wrongAud, jwt.SigningMethodRS256)); err == nil {
		t.Fatal("wrong audience must be rejected")
	}
}

func TestVerifyRejectsUnknownKid(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{})
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	raw := ti.sign(t, other, "unknown-kid", baseClaims(ti.server.URL+"/oidc"), jwt.SigningMethodRS256)
	if _, err := c.VerifyAccessToken(context.Background(), raw); err == nil {
		t.Fatal("unknown kid must be rejected")
	}
}

func TestVerifyAcceptsRotatedKey(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{})
	// 先验证旧 key，让缓存建立。
	old := ti.sign(t, ti.key, ti.kid, baseClaims(ti.server.URL+"/oidc"), jwt.SigningMethodRS256)
	if _, err := c.VerifyAccessToken(context.Background(), old); err != nil {
		t.Fatalf("old key: %v", err)
	}
	// 轮换出新 key 后，未知 kid 触发重新拉取并接受新签名。
	rotated, _ := rsa.GenerateKey(rand.Reader, 2048)
	ti.rotate = rotated
	newTok := ti.sign(t, rotated, "test-kid-2", baseClaims(ti.server.URL+"/oidc"), jwt.SigningMethodRS256)
	// 最小重取间隔为 30s，测试里把缓存时间戳推老，模拟 TTL 过期后的正常重取。
	c.jwks.mu.Lock()
	c.jwks.fetchedAt = time.Now().Add(-time.Hour)
	c.jwks.mu.Unlock()
	if err := c.refreshJWKS(context.Background()); err != nil {
		t.Fatalf("refresh jwks: %v", err)
	}
	if _, err := c.VerifyAccessToken(context.Background(), newTok); err != nil {
		t.Fatalf("rotated key: %v", err)
	}
}

func TestVerifyFailsClosedWhenJWKSUnavailable(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{})
	token := ti.sign(t, ti.key, ti.kid, baseClaims(ti.server.URL+"/oidc"), jwt.SigningMethodRS256)
	ti.broken = true
	if _, err := c.VerifyAccessToken(context.Background(), token); err == nil {
		t.Fatal("jwks unavailable must fail closed")
	}
}

func TestOpaqueTokenViaUserinfo(t *testing.T) {
	ti := newTestIssuer(t)
	c := ti.newClient(t, Config{AllowOpaqueToken: true})
	id, err := c.VerifyAccessToken(context.Background(), "opaque-token-good")
	if err != nil {
		t.Fatalf("opaque: %v", err)
	}
	if id.Subject != "opaque-sub" || id.TokenType != "opaque" {
		t.Fatalf("identity = %+v", id)
	}
	if _, err := c.VerifyAccessToken(context.Background(), "opaque-token-bad"); err == nil {
		t.Fatal("invalid opaque token must be rejected")
	}

	strict := ti.newClient(t, Config{AllowOpaqueToken: false})
	if _, err := strict.VerifyAccessToken(context.Background(), "opaque-token-good"); err == nil {
		t.Fatal("opaque token must be rejected when disabled")
	}
}

func TestParseJWKSRejectsSymmetricKeys(t *testing.T) {
	keys, err := parseJWKS([]byte(`{"keys":[{"kty":"oct","kid":"hmac","k":"c2VjcmV0"}]}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(keys) != 0 {
		t.Fatal("symmetric keys must be ignored")
	}
}

func TestDiscoverRequiresHTTPSIssuer(t *testing.T) {
	if _, err := NewClient(Config{Issuer: "http://insecure.example.com/oidc"}); err == nil {
		t.Fatal("non-https issuer must be rejected")
	}
	if _, err := NewClient(Config{}); err == nil {
		t.Fatal("empty issuer must be rejected")
	}
}

var _ = strings.TrimSpace
