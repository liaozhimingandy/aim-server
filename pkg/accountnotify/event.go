// Package accountnotify 实现「AIM 团队」系统账号的账号事件通知。
//
// 职责边界（重要）：
//   - 本包只负责「账号事件 → 通知决策 → 投递一条 IM 消息」的策略与幂等；
//   - 消息持久化、会话创建/更新、Seq 分配、未读计数、在线推送、离线同步、离线 Push
//     全部沿用既有 IM 消息链路（msg.SendMsg），本包不自己写消息库。
//
// 因此本包不含任何数据库或 gRPC 依赖，只依赖两个很窄的接口：
// Store（事件台账）与 Sender（消息投递）。
package accountnotify

import (
	"strings"
	"time"
)

// EventType 是稳定的账号事件枚举。
//
// 命名沿用「域.动作」的既有习惯（如 auth.device、im.sendText），
// 不使用驼峰，避免与既有事件协议冲突。
type EventType string

const (
	EventRegistered      EventType = "account.registered"
	EventFirstLogin      EventType = "account.first_login"
	EventLogin           EventType = "account.login"
	EventNewDeviceLogin  EventType = "account.new_device_login"
	EventSuspiciousLogin EventType = "account.suspicious_login"
	EventPasswordChanged EventType = "account.password_changed"
	EventPasswordReset   EventType = "account.password_reset"
	EventMFAEnabled      EventType = "account.mfa_enabled"
	EventMFADisabled     EventType = "account.mfa_disabled"
	EventDeviceRevoked   EventType = "account.device_revoked"
	EventDisabled        EventType = "account.disabled"
	EventRestored        EventType = "account.restored"
	EventSecurityChanged EventType = "account.security_changed"
)

// RiskLevel 决定客户端展示强调程度，也决定频率限制的豁免级别。
type RiskLevel string

const (
	RiskInfo     RiskLevel = "info"
	RiskWarning  RiskLevel = "warning"
	RiskCritical RiskLevel = "critical"
)

// Source 记录事件来源，便于排障时区分「服务端认证链路」与「账户中心回调」。
type Source string

const (
	SourceAuthLogin Source = "auth.login"
	SourceAuthQR    Source = "auth.qr"
	SourceAuthDevic Source = "auth.device"
	SourceAccount   Source = "account.center"
)

// Event 是一条标准化的账号事件。
//
// 约束：
//   - EventID 必须在「同一业务事实」上稳定：重试、多实例并发、账户中心重复回调都得到同一个 ID；
//   - AccountID / UserID 只能来自服务端可信链路（Logto 令牌校验结果或内部映射），
//     绝不接受客户端直接提交；
//   - Metadata 只放可公开展示的字段，禁止写入 Token、密码、完整 IP。
type Event struct {
	EventID    string            `json:"event_id"`
	Type       EventType         `json:"event_type"`
	AccountID  string            `json:"account_id,omitempty"`
	UserID     string            `json:"user_id"`
	DeviceID   string            `json:"device_id,omitempty"`
	DeviceType string            `json:"device_type,omitempty"`
	DeviceName string            `json:"device_name,omitempty"`
	Platform   string            `json:"platform,omitempty"`
	OccurredAt time.Time         `json:"occurred_at"`
	Source     Source            `json:"source,omitempty"`
	RiskLevel  RiskLevel         `json:"risk_level,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// Valid 做最小完整性校验，避免把不完整的事件写进台账。
func (e Event) Valid() bool {
	return strings.TrimSpace(e.EventID) != "" &&
		strings.TrimSpace(e.UserID) != "" &&
		strings.TrimSpace(string(e.Type)) != ""
}

// Risk 在未显式设置时按事件类型给出默认风险级别。
func (e Event) Risk() RiskLevel {
	if e.RiskLevel != "" {
		return e.RiskLevel
	}
	switch e.Type {
	case EventSuspiciousLogin, EventSecurityChanged, EventDisabled:
		return RiskCritical
	case EventNewDeviceLogin, EventDeviceRevoked, EventPasswordChanged,
		EventPasswordReset, EventMFAEnabled, EventMFADisabled, EventRestored:
		return RiskWarning
	default:
		return RiskInfo
	}
}

// ---------------------------------------------------------------- 事件 ID ---
//
// 事件 ID 的确定性是整套幂等机制的基础：
// 同一个「用户 + 事件类型 + 对象」永远得到同一个字符串，因此
//   - 账户中心重复回调         → 同一 ID
//   - 登录接口被客户端重试     → 同一 ID
//   - 多实例并发处理           → 同一 ID
//   - 服务重启后重放           → 同一 ID
// 台账表对 event_id 建主键，插入冲突即代表「已投递过」。

// RegisteredEventID 注册/首次建号事件。
func RegisteredEventID(userID string) string {
	return "account.registered:" + userID
}

// FirstLoginEventID 首次登录事件（一个用户只会有一条）。
func FirstLoginEventID(userID string) string {
	return "account.first_login:" + userID
}

// NewDeviceEventID 新设备登录事件（同一用户同一设备只会有一条）。
func NewDeviceEventID(userID, deviceID string) string {
	return "account.new_device_login:" + userID + ":" + deviceID
}

// LoginEventID 常规登录成功事件。以本次登录签发的 session_id 作为幂等键：
// 同一次登录的服务端重试不会重复通知，但用户每次主动重新登录都会产生一条登录提醒。
func LoginEventID(userID, sessionID string) string {
	return "account.login:" + userID + ":" + sessionID
}

// DeviceRevokedEventID 设备被撤销事件；同一设备的每次撤销动作都应生成新 ID，
// 因此由调用方传入撤销时刻。
func DeviceRevokedEventID(userID, deviceID string, at time.Time) string {
	return "account.device_revoked:" + userID + ":" + deviceID + ":" + itoa(at.UnixMilli())
}

// SecurityEventID 账号安全类事件（密码、MFA、禁用/恢复）的 ID。
// 由账户中心给出稳定的外部事件 ID 时优先使用外部 ID，这里只做兜底。
func SecurityEventID(t EventType, userID string, at time.Time) string {
	return string(t) + ":" + userID + ":" + itoa(at.UnixMilli())
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}