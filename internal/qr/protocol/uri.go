package protocol

import (
	"net/url"
	"strings"

	"aim/aim-server/pkg/common/servererrs"
)

const InvitePathPrefix = "/invite/"

// BuildInviteURI 构造统一邀请链接路径 /invite/{token}。
func BuildInviteURI(token string) string {
	return InvitePathPrefix + token
}

// BuildInviteURL 构造带域名的邀请链接。
func BuildInviteURL(baseURL, token string) string {
	return strings.TrimRight(baseURL, "/") + InvitePathPrefix + token
}

// ParseInviteURI 从完整 URL、相对路径 /invite/{token} 或裸 Token 中解析 Token。
func ParseInviteURI(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", servererrs.ErrInvalidInviteToken.Wrap()
	}
	// 裸 Token：直接校验。
	if !strings.ContainsAny(raw, "/:?#") {
		if err := ValidateToken(raw); err != nil {
			return "", err
		}
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", servererrs.ErrInvalidInviteToken.Wrap()
	}
	path := u.Path
	if path == "" {
		path = raw
		if idx := strings.IndexAny(path, "?#"); idx >= 0 {
			path = path[:idx]
		}
	}
	if !strings.HasPrefix(path, InvitePathPrefix) {
		return "", servererrs.ErrInvalidInviteToken.Wrap()
	}
	token := strings.TrimPrefix(path, InvitePathPrefix)
	if strings.Contains(token, "/") {
		return "", servererrs.ErrInvalidInviteToken.Wrap()
	}
	if err := ValidateToken(token); err != nil {
		return "", err
	}
	return token, nil
}
