// Package username 实现 AIM 公开用户名（user_name）的唯一规则来源。
//
// 规则（AIM_USERNAME_STANDARD.md v1.0）：
//   - 长度 3~32 个字符；
//   - 只允许 ASCII 字母、数字、下划线；
//   - 首字符必须是字母；
//   - 大小写不敏感：规范化 = ASCII 小写，唯一性以规范化值为准；
//   - 空字符串视为"未设置"，不占用唯一名额；
//   - 禁用保留字，避免冒充官方账号。
//
// 数据库层用 `check (user_name ~ '^[A-Za-z][A-Za-z0-9_]{2,31}$')` +
// `unique index on (lower(user_name))` 兜底，服务层用本包校验，
// 两边规则必须保持一致（有单元测试对拍）。
package username

import (
	"strings"
)

const (
	MinLen = 3
	MaxLen = 32
)

// Reason 是用户名不可用的原因码，与协议里的 reason 字段一致。
type Reason string

const (
	ReasonEmpty       Reason = "empty"
	ReasonInvalid     Reason = "invalid_format"
	ReasonTaken       Reason = "taken"
	ReasonReserved    Reason = "reserved"
	ReasonUnchanged   Reason = "unchanged"
	ReasonNotSetOwner Reason = "not_set"
)

// reserved 是禁止注册的保留用户名（小写）。
// 目的：防止冒充官方/系统账号，避免"aim_admin"这类钓鱼号。
var reserved = map[string]struct{}{
	"admin":         {},
	"administrator": {},
	"aim":           {},
	"aimadmin":      {},
	"aimsupport":    {},
	"help":          {},
	"official":      {},
	"root":          {},
	"support":       {},
	"system":        {},
	"service":       {},
	"security":      {},
	"team":          {},
	"notice":        {},
	"notification":  {},
}

// Normalize 返回规范化后的用户名（ASCII 小写）。
// 只做大小写规范化，不做去空格/替换等"宽容"处理——宽容处理会产生歧义。
func Normalize(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// IsReserved 判断是否为保留字（入参需已 Normalize）。
func IsReserved(normalized string) bool {
	_, ok := reserved[normalized]
	return ok
}

// Validate 校验用户名格式，返回原因码（空字符串表示合法）。
// 只校验格式，不判断是否被占用（占用由数据库唯一索引判定）。
func Validate(name string) Reason {
	if strings.TrimSpace(name) == "" {
		return ReasonEmpty
	}
	// 长度按字符数（rune 计数）：规则只允许 ASCII，所以等价于字节数，但用 rune 更稳。
	r := []rune(strings.TrimSpace(name))
	if len(r) < MinLen || len(r) > MaxLen {
		return ReasonInvalid
	}
	for i, c := range r {
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		case c == '_' && i > 0:
		default:
			// 首字符是数字/下划线，或出现其他任何字符（中文、Emoji、空格、@ 等）
			return ReasonInvalid
		}
	}
	if IsReserved(Normalize(name)) {
		return ReasonReserved
	}
	return ""
}
