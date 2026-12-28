// Package officialaccount 承载 AIM 官方账号平台（Official Accounts）的领域规则：
// 角色权限矩阵、能力开关、认证状态机、用户名与关注通知策略校验。
//
// 设计约束（与 docs/official-accounts 一致）：
//   - 官方账号是独立业务主体，权限判断只依据「成员角色 + 账号能力」，
//     绝不依据 category 硬编码（例如 category == MEDIA 不能直接决定能不能发文章）。
//   - 所有校验都必须能在 Server 端独立判定，客户端传入的任何角色/能力字段一律不采信。
//   - 本包不依赖数据库与 gin，便于单元测试覆盖越权、停用、撤销等边界。
package officialaccount

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Category 是官方账号的业务类别。它只用于展示与运营筛选，不参与权限判断。
type Category string

const (
	CategoryPlatform     Category = "PLATFORM"
	CategoryBusiness     Category = "BUSINESS"
	CategoryBrand        Category = "BRAND"
	CategoryMedia        Category = "MEDIA"
	CategoryOrganization Category = "ORGANIZATION"
	CategoryCreator      Category = "CREATOR"
)

var validCategories = map[Category]bool{
	CategoryPlatform: true, CategoryBusiness: true, CategoryBrand: true,
	CategoryMedia: true, CategoryOrganization: true, CategoryCreator: true,
}

// VerifyStatus 是认证状态机。
type VerifyStatus string

const (
	VerifyUnverified VerifyStatus = "UNVERIFIED"
	VerifyPending    VerifyStatus = "PENDING"
	VerifyVerified   VerifyStatus = "VERIFIED"
	VerifyRejected   VerifyStatus = "REJECTED"
	VerifyExpired    VerifyStatus = "EXPIRED"
	VerifyRevoked    VerifyStatus = "REVOKED"
)

// AccountStatus 是运营状态，与认证状态相互独立：认证通过不等于账号不会被封禁。
type AccountStatus string

const (
	StatusActive   AccountStatus = "ACTIVE"
	StatusDisabled AccountStatus = "DISABLED"
	StatusArchived AccountStatus = "ARCHIVED"
)

// Role 是官方账号内的成员角色。
type Role string

const (
	RoleOwner    Role = "OWNER"
	RoleAdmin    Role = "ADMIN"
	RoleEditor   Role = "EDITOR"
	RoleOperator Role = "OPERATOR"
	RoleAnalyst  Role = "ANALYST"
)

var validRoles = map[Role]bool{
	RoleOwner: true, RoleAdmin: true, RoleEditor: true, RoleOperator: true, RoleAnalyst: true,
}

// Permission 是服务端判权的最小单位。
type Permission string

const (
	PermAccountRead     Permission = "account.read"
	PermAccountUpdate   Permission = "account.update"
	PermVerifySubmit    Permission = "account.verify.submit"
	PermMemberRead      Permission = "member.read"
	PermMemberManage    Permission = "member.manage"
	PermOwnerTransfer   Permission = "member.owner_transfer"
	PermPostRead        Permission = "post.read"
	PermPostWrite       Permission = "post.write"
	PermPostPublish     Permission = "post.publish"
	PermBroadcastWrite  Permission = "broadcast.write"
	PermBroadcastSend   Permission = "broadcast.publish"
	PermMessageReply    Permission = "message.reply"
	PermAnalyticsRead   Permission = "analytics.read"
	PermReportModerate  Permission = "report.moderate"
	PermVerificationRev Permission = "verification.review"
)

// rolePermissions 是角色 → 权限矩阵。权限收紧只能改这里，避免散落在 handler。
var rolePermissions = map[Role]map[Permission]bool{
	RoleOwner: allPermissions(),
	RoleAdmin: setOf(
		PermAccountRead, PermAccountUpdate, PermVerifySubmit,
		PermMemberRead, PermMemberManage,
		PermPostRead, PermPostWrite, PermPostPublish,
		PermBroadcastWrite, PermBroadcastSend, PermMessageReply, PermAnalyticsRead,
	),
	RoleEditor: setOf(
		PermAccountRead, PermPostRead, PermPostWrite, PermPostPublish, PermAnalyticsRead,
	),
	RoleOperator: setOf(
		PermAccountRead, PermPostRead, PermBroadcastWrite, PermBroadcastSend,
		PermMessageReply, PermAnalyticsRead,
	),
	RoleAnalyst: setOf(
		PermAccountRead, PermPostRead, PermAnalyticsRead,
	),
}

func allPermissions() map[Permission]bool {
	return setOf(
		PermAccountRead, PermAccountUpdate, PermVerifySubmit,
		PermMemberRead, PermMemberManage, PermOwnerTransfer,
		PermPostRead, PermPostWrite, PermPostPublish,
		PermBroadcastWrite, PermBroadcastSend, PermMessageReply,
		PermAnalyticsRead, PermReportModerate, PermVerificationRev,
	)
}

func setOf(items ...Permission) map[Permission]bool {
	m := make(map[Permission]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

// ErrCode 便于 handler 映射成统一错误码，避免各 handler 自定义错误文案。
type ErrCode string

const (
	CodeInvalidArgument  ErrCode = "invalid_argument"
	CodeRoleUnknown      ErrCode = "role_unknown"
	CodeForbidden        ErrCode = "forbidden"
	CodeCapabilityDenied ErrCode = "capability_denied"
	CodeAccountDisabled  ErrCode = "account_disabled"
	CodeMemberRevoked    ErrCode = "member_revoked"
	CodeIllegalTransit   ErrCode = "illegal_verification_transition"
	CodeRateLimited      ErrCode = "rate_limited"
)

// Error 是领域层错误，携带错误码。
type Error struct {
	Code ErrCode
	Msg  string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Msg }

func newError(code ErrCode, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// ErrInvalidAccount 表示账号不存在（handler 统一映射成 1004）。
func ErrInvalidAccount() *Error {
	return newError(CodeInvalidArgument, "official account not found")
}

// ErrNotMember 表示当前用户不是该账号成员（IDOR 防护的第一道门）。
func ErrNotMember() *Error {
	return newError(CodeForbidden, "not a member of this official account")
}

// PermissionsOf 返回角色对应的权限码列表，供客户端隐藏无权限入口。
// 注意：客户端隐藏只是体验，真正的判权永远在 Server 端 Authorize。
func PermissionsOf(role Role) []string {
	perms := rolePermissions[role]
	out := make([]string, 0, len(perms))
	for _, p := range allPermissionOrder {
		if perms[p] {
			out = append(out, string(p))
		}
	}
	return out
}

var allPermissionOrder = []Permission{
	PermAccountRead, PermAccountUpdate, PermVerifySubmit,
	PermMemberRead, PermMemberManage, PermOwnerTransfer,
	PermPostRead, PermPostWrite, PermPostPublish,
	PermBroadcastWrite, PermBroadcastSend, PermMessageReply,
	PermAnalyticsRead, PermReportModerate, PermVerificationRev,
}

// AsError 把任意 error 转成 *Error，便于统一映射错误码。
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// RoleHas 判断角色是否拥有某权限（不涉及能力开关）。
func RoleHas(role Role, perm Permission) bool {
	if !validRoles[role] {
		return false
	}
	return rolePermissions[role][perm]
}

// capabilityKey 把权限映射到能力开关；空字符串表示不受能力约束。
func capabilityKey(perm Permission) string {
	switch perm {
	case PermPostWrite, PermPostPublish:
		return CapPost
	case PermBroadcastWrite, PermBroadcastSend:
		return CapBroadcast
	case PermMessageReply:
		return CapDirectMessage
	case PermAnalyticsRead:
		return CapAnalytics
	}
	return ""
}

// Capabilities 是账号能力开关。
type Capabilities map[string]bool

const (
	CapPost          = "post"
	CapBroadcast     = "broadcast"
	CapDirectMessage = "direct_message"
	CapAutoReply     = "auto_reply"
	CapMenu          = "menu"
	CapServiceTeam   = "service_team"
	CapOpenAPI       = "open_api"
	CapAnalytics     = "analytics"
)

var knownCapabilities = map[string]bool{
	CapPost: true, CapBroadcast: true, CapDirectMessage: true, CapAutoReply: true,
	CapMenu: true, CapServiceTeam: true, CapOpenAPI: true, CapAnalytics: true,
}

// NormalizeCapabilities 只保留已知能力键，避免脏 key 进入数据库。
func NormalizeCapabilities(in map[string]bool) Capabilities {
	out := make(Capabilities, len(in))
	for k, v := range in {
		if knownCapabilities[k] && v {
			out[k] = true
		}
	}
	return out
}

// DefaultCapabilities 按类别给出保守默认能力：仍需平台审核后再放开进阶能力。
func DefaultCapabilities(cat Category) Capabilities {
	switch cat {
	case CategoryPlatform:
		return Capabilities{CapPost: true, CapBroadcast: true, CapDirectMessage: true, CapAnalytics: true}
	case CategoryMedia:
		return Capabilities{CapPost: true, CapBroadcast: true, CapDirectMessage: true, CapAnalytics: true}
	default:
		return Capabilities{CapPost: true, CapDirectMessage: true, CapAnalytics: true}
	}
}

// Authorize 是唯一的判权入口：先看账号运营状态，再看成员状态，最后看角色与能力。
//
// 已撤销成员（status=REVOKED）与已禁用账号（DISABLED/ARCHIVED）一律拒绝，
// 保证「撤销即时生效」「禁用账号停止运营」不依赖客户端。
func Authorize(status AccountStatus, role Role, memberActive bool, caps Capabilities, perm Permission) error {
	if status != StatusActive {
		return newError(CodeAccountDisabled, "official account is %s", status)
	}
	if !memberActive {
		return newError(CodeMemberRevoked, "membership is not active")
	}
	if !validRoles[role] {
		return newError(CodeRoleUnknown, "unknown role %q", role)
	}
	if !RoleHas(role, perm) {
		return newError(CodeForbidden, "role %s lacks %s", role, perm)
	}
	if key := capabilityKey(perm); key != "" && !caps[key] {
		return newError(CodeCapabilityDenied, "capability %s is disabled", key)
	}
	return nil
}

// ---------- 认证状态机 ----------

var verifyTransitions = map[VerifyStatus]map[VerifyStatus]bool{
	VerifyUnverified: {VerifyPending: true},
	VerifyRejected:   {VerifyPending: true},
	VerifyExpired:    {VerifyPending: true},
	VerifyRevoked:    {VerifyPending: true},
	VerifyPending:    {VerifyVerified: true, VerifyRejected: true},
	VerifyVerified:   {VerifyExpired: true, VerifyRevoked: true},
}

// CanTransitionVerify 判断认证状态迁移是否合法。
func CanTransitionVerify(from, to VerifyStatus) bool {
	return verifyTransitions[from][to]
}

// CheckTransitionVerify 返回带错误码的判定结果。
func CheckTransitionVerify(from, to VerifyStatus) error {
	if CanTransitionVerify(from, to) {
		return nil
	}
	return newError(CodeIllegalTransit, "cannot move verification from %s to %s", from, to)
}

// IsVerified 只在 VERIFIED 且未过期时返回 true。
func IsVerified(status VerifyStatus, expiresAt *time.Time, now time.Time) bool {
	if status != VerifyVerified {
		return false
	}
	if expiresAt != nil && !expiresAt.IsZero() && expiresAt.Before(now) {
		return false
	}
	return true
}

// ---------- 用户名 ----------

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.]{2,31}$`)

// reservedUsernames 防止官方账号占用品牌/系统级标识造成冒充。
var reservedUsernames = map[string]bool{
	"aim": true, "aim_team": true, "admin": true, "administrator": true,
	"system": true, "support": true, "official": true, "root": true, "security": true,
}

// NormalizeUsername 统一小写并去空白；调用方必须使用返回值落库。
func NormalizeUsername(in string) string {
	return strings.ToLower(strings.TrimSpace(in))
}

// ValidateUsername 校验格式与保留名。首个字符不能是 . 或 _，避免与 ID 前缀混淆。
func ValidateUsername(in string) (string, error) {
	name := NormalizeUsername(in)
	if !usernamePattern.MatchString(name) {
		return "", newError(CodeInvalidArgument, "username must match ^[a-z0-9][a-z0-9_.]{2,31}$")
	}
	if reservedUsernames[name] {
		return "", newError(CodeInvalidArgument, "username %q is reserved", name)
	}
	// 明确拒绝与内部 ID 前缀同形的用户名：u_ (用户) / g_ (群) / oa_ (官方账号) /
	// si_、sn_、n_、sg_ (会话)。否则 username 与 user_id 在日志和协议里无法区分。
	for _, prefix := range []string{"u_", "g_", "oa_", "si_", "sn_", "n_", "sg_"} {
		if strings.HasPrefix(name, prefix) {
			return "", newError(CodeInvalidArgument, "username must not start with internal prefix %q", prefix)
		}
	}
	return name, nil
}

// ValidateCategory 校验业务类别。
func ValidateCategory(in string) (Category, error) {
	cat := Category(strings.ToUpper(strings.TrimSpace(in)))
	if !validCategories[cat] {
		return "", newError(CodeInvalidArgument, "unknown category %q", in)
	}
	return cat, nil
}

// ValidateRole 校验成员角色。
func ValidateRole(in string) (Role, error) {
	role := Role(strings.ToUpper(strings.TrimSpace(in)))
	if !validRoles[role] {
		return "", newError(CodeRoleUnknown, "unknown role %q", in)
	}
	return role, nil
}

// ---------- 通知偏好 ----------

// NotifyKeys 是可被用户单独控制的官方账号通知类型。
// announcement（重要公告）与 marketing（营销）必须分开：
// AIM Team 的安全/系统公告不能被营销开关屏蔽。
var NotifyKeys = map[string]bool{
	"post": true, "activity": true, "marketing": true, "announcement": true,
}

// DefaultNotifyPolicy 默认关闭营销通知，其余开启。
func DefaultNotifyPolicy() map[string]bool {
	return map[string]bool{"post": true, "activity": true, "marketing": false, "announcement": true}
}

// NormalizeNotifyPolicy 合并用户输入与默认值，未知键忽略。
func NormalizeNotifyPolicy(in map[string]bool) map[string]bool {
	out := DefaultNotifyPolicy()
	for k, v := range in {
		if NotifyKeys[k] {
			out[k] = v
		}
	}
	return out
}

// ShouldNotify 判断某类通知是否应触达该用户。
// announcement 永远放行：安全与平台公告不受营销偏好影响。
func ShouldNotify(policy map[string]bool, key string) bool {
	if key == "" || key == "announcement" {
		return true
	}
	if policy == nil {
		return DefaultNotifyPolicy()[key]
	}
	v, ok := policy[key]
	if !ok {
		return DefaultNotifyPolicy()[key]
	}
	return v
}

// BroadcastNotifyKey 把动态类型映射成用户可控的通知类型。
func BroadcastNotifyKey(contentType string) string {
	switch strings.ToUpper(strings.TrimSpace(contentType)) {
	case "ANNOUNCEMENT":
		return "announcement"
	case "ACTIVITY":
		return "activity"
	default:
		return "post"
	}
}

// ---------- 分页 ----------

const (
	defaultPageSize = 20
	maxPageSize     = 50
)

// NormalizePagination 统一分页参数，防止被超大 page_size 拖库。
func NormalizePagination(page, size int) (int, int) {
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = defaultPageSize
	}
	if size > maxPageSize {
		size = maxPageSize
	}
	return page, size
}