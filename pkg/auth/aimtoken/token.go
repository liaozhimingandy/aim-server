// Package aimtoken 负责 AIM 自有令牌：签发 Access Token、生成/哈希 Refresh Token。
//
// AIM SDK 与 IM 业务只认 AIM 签发的令牌，Logto 令牌只用于 /auth/logto/exchange 一步。
// Access Token 沿用 AIM 现有 JWT 形态（HS256 + 共享密钥），并在其上补齐
// iss/sub/aud/jti/device_id/session_id，使既有 msggateway / API 中间件无需改动即可校验。
package aimtoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"time"

	"github.com/aim-im/aim-tools/errs"
	"github.com/golang-jwt/jwt/v4"
)

// Issue 常量：令牌归属与受众，避免 AIM Token 被当成别的系统的令牌使用。
const (
	IssuerName = "aim-server"
	Aud        = "aim-im"

	// TokenTypeAccess 明确令牌类型，便于将来区分其它用途的 AIM 令牌。
	TokenTypeAccess = "access"
)

// Claims 是 AIM Access Token 的声明集合。
//
// 注意：UserID / PlatformID 的 JSON key 必须与 aim-tools/tokenverify.Claims 一致
// （Go 字段名默认序列化），否则既有的 ParseToken / msggateway 会读不到身份。
type Claims struct {
	UserID     string `json:"UserID"`
	PlatformID int    `json:"PlatformID"`
	DeviceID   string `json:"DeviceID,omitempty"`
	SessionID  string `json:"SessionID,omitempty"`
	TokenType  string `json:"TokenType,omitempty"`
	jwt.RegisteredClaims
}

// Signer 负责签发 AIM Access Token 与生成 Refresh Token。
type Signer struct {
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
}

// NewIssuer 构造签发器。secret 与现有 IM 共享密钥一致，保证 tokenverify 可验签。
func NewSigner(secret string, accessTTL, refreshTTL time.Duration) (*Signer, error) {
	if secret == "" {
		return nil, errs.New("aimtoken: empty signing secret")
	}
	if accessTTL <= 0 {
		accessTTL = 2 * time.Hour
	}
	if refreshTTL <= 0 {
		refreshTTL = 30 * 24 * time.Hour
	}
	return &Signer{secret: []byte(secret), accessTTL: accessTTL, refreshTTL: refreshTTL}, nil
}

// AccessTTL 返回 Access Token 有效期。
func (i *Signer) AccessTTL() time.Duration { return i.accessTTL }

// RefreshTTL 返回 Refresh Token 有效期。
func (i *Signer) RefreshTTL() time.Duration { return i.refreshTTL }

// IssueAccess 签发 AIM Access Token。
func (i *Signer) IssueAccess(userID string, platformID int, deviceID, sessionID string) (string, time.Time, error) {
	now := time.Now()
	// 与 tokenverify.BuildClaims 一样留 5 秒的签发时间回退，避免客户端与服务器时钟微小偏差导致 not valid yet。
	issued := now.Add(-5 * time.Second)
	exp := now.Add(i.accessTTL)
	jti, err := RandomToken(16)
	if err != nil {
		return "", time.Time{}, err
	}
	claims := Claims{
		UserID:     userID,
		PlatformID: platformID,
		DeviceID:   deviceID,
		SessionID:  sessionID,
		TokenType:  TokenTypeAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    IssuerName,
			Subject:   userID,
			Audience:  jwt.ClaimStrings{Aud},
			ExpiresAt: jwt.NewNumericDate(exp),
			IssuedAt:  jwt.NewNumericDate(issued),
			NotBefore: jwt.NewNumericDate(issued),
			ID:        jti,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, errs.WrapMsg(err, "aimtoken: sign access token")
	}
	return signed, exp, nil
}

// ParseAccess 校验 AIM Access Token 的签名与声明（不做 Redis 白名单/会话状态检查）。
func (i *Signer) ParseAccess(raw string) (*Claims, error) {
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errs.New("aimtoken: unexpected alg " + t.Method.Alg())
		}
		return i.secret, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil {
		return nil, errs.WrapMsg(err, "aimtoken: parse access token")
	}
	if !token.Valid {
		return nil, errs.New("aimtoken: access token invalid")
	}
	if claims.Issuer != IssuerName {
		return nil, errs.New("aimtoken: issuer mismatch")
	}
	if claims.Subject != "" && claims.Subject != claims.UserID {
		return nil, errs.New("aimtoken: subject mismatch")
	}
	return claims, nil
}

// RandomToken 生成 URL 安全的随机串（默认 32 字节）。
func RandomToken(n int) (string, error) {
	if n <= 0 {
		n = 32
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", errs.WrapMsg(err, "aimtoken: rand read")
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken 返回 Refresh Token 的存储形态：SHA-256 十六进制。
// 明文只在签发时返回客户端一次，服务端只留哈希。
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
