package protocol

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"aim/aim-server/pkg/common/servererrs"
)

const (
	// TokenBytes 原始随机 Token 字节数（256 bit）。
	TokenBytes = 32
	// TokenLength Base64URL 无填充编码后的长度。
	TokenLength = 43
)

// GenerateToken 使用 crypto/rand 生成 32 字节随机 Token，并以 Base64URL 无填充编码。
func GenerateToken() (string, error) {
	buf := make([]byte, TokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken 返回 Token 的 SHA256 十六进制摘要（64 位小写），数据库只保存该摘要。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidateToken 校验 Token 的格式与规范性。
func ValidateToken(token string) error {
	if len(token) != TokenLength || strings.TrimSpace(token) != token {
		return servererrs.ErrInvalidInviteToken.Wrap()
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return servererrs.ErrInvalidInviteToken.Wrap()
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != TokenBytes {
		return servererrs.ErrInvalidInviteToken.Wrap()
	}
	// 拒绝非规范编码（末尾未使用比特非零）。
	if base64.RawURLEncoding.EncodeToString(raw) != token {
		return servererrs.ErrInvalidInviteToken.Wrap()
	}
	return nil
}
