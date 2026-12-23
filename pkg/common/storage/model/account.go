package model

import (
	"errors"
	"time"
)

var (
	// ErrAccountNotFound 表示目标用户不存在。
	ErrAccountNotFound = errors.New("model: account not found")
	// ErrAccountDeleted 表示目标账号已删除，禁止再执行启用/禁用。
	ErrAccountDeleted = errors.New("model: account has been deleted")
	// ErrRequestIDConflict 表示同一个幂等 request_id 被用于不同目标或不同操作。
	ErrRequestIDConflict = errors.New("model: request_id conflict")
)

// 账号状态是核心安全控制，使用独立于 ex 扩展字段的正式枚举。
const (
	AccountStatusNormal   int16 = 0
	AccountStatusDisabled int16 = 1
	AccountStatusDeleted  int16 = 2
)

const (
	BanTypeNone      = ""
	BanTypeTemporary = "temporary"
	BanTypePermanent = "permanent"
)

const (
	BanStatusActive    = "active"
	BanStatusExpired   = "expired"
	BanStatusRevoked   = "revoked"
	BanStatusCompleted = "completed"
)

const (
	BanOperationDisable     = "disable"
	BanOperationEnable      = "enable"
	BanOperationForceLogout = "force_logout"
	BanOperationAutoExpire  = "auto_expire"
)

const (
	BanResultPending = "pending"
	BanResultSuccess = "success"
	BanResultPartial = "partial"
	BanResultFailed  = "failed"
)

// UserAccount 是 im_user 账号控制字段的只读投影。
// 与 User（基础资料模型）分离，避免影响现有用户资料查询与扫描。
type UserAccount struct {
	UserID          string
	Status          int16
	DisabledAt      *time.Time
	DisabledUntil   *time.Time
	Reason          string
	DisabledBy      string
	AppManagerLevel int64
	Nickname        string
	FaceURL         string
}

// EffectiveStatus 将已过期的临时封禁视作 normal，同时保留数据库持久化状态等待定时任务收敛。
func (a *UserAccount) EffectiveStatus(now time.Time) int16 {
	if a == nil {
		return AccountStatusNormal
	}
	if a.Status == AccountStatusDisabled && a.DisabledUntil != nil && !a.DisabledUntil.After(now) {
		return AccountStatusNormal
	}
	return a.Status
}

// IsEffectivelyDisabled 判断当前时刻账号是否处于禁用状态。
func (a *UserAccount) IsEffectivelyDisabled(now time.Time) bool {
	return a != nil && a.EffectiveStatus(now) == AccountStatusDisabled
}

// UserBanRecord 同时承载封禁历史和操作审计。
type UserBanRecord struct {
	ID              string     `json:"id"`
	OperationID     string     `json:"operation_id"`
	RequestID       string     `json:"request_id,omitempty"`
	UserID          string     `json:"user_id"`
	TargetUserID    string     `json:"target_user_id"`
	OperatorAdminID string     `json:"operator_admin_id"`
	OperationType   string     `json:"operation_type"`
	Reason          string     `json:"reason"`
	BanType         string     `json:"ban_type"`
	StartAt         *time.Time `json:"start_at,omitempty"`
	ExpireAt        *time.Time `json:"expire_at,omitempty"`
	Status          string     `json:"status"`
	BeforeStatus    int16      `json:"before_status"`
	AfterStatus     int16      `json:"after_status"`
	OperationTime   time.Time  `json:"operation_time"`
	OperationResult string     `json:"operation_result"`
	FailureReason   string     `json:"failure_reason,omitempty"`
	Source          string     `json:"source"`
	ReleasedAt      *time.Time `json:"released_at,omitempty"`
	ReleasedBy      string     `json:"released_by,omitempty"`
	ReleaseReason   string     `json:"release_reason,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// UserSessionView 是管理员查询用户会话时的安全投影，不包含任何 Token/哈希。
type UserSessionView struct {
	SessionID     string     `json:"session_id"`
	DeviceID      string     `json:"device_id"`
	DeviceType    string     `json:"device_type"`
	DeviceName    string     `json:"device_name"`
	Platform      string     `json:"platform"`
	OSVersion     string     `json:"os_version"`
	AppVersion    string     `json:"app_version"`
	DeviceStatus  string     `json:"device_status"`
	LoginAt       time.Time  `json:"login_at"`
	LastActiveAt  *time.Time `json:"last_active_at,omitempty"`
	LastRefreshAt *time.Time `json:"last_refresh_at,omitempty"`
	ExpiresAt     time.Time  `json:"expires_at"`
	SessionStatus string     `json:"session_status"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	RevokeReason  string     `json:"revoke_reason,omitempty"`
}

// BanRecordFilter 是封禁记录查询条件。
type BanRecordFilter struct {
	UserID   string
	Status   string
	Page     int
	PageSize int
	Order    string // asc / desc
}

// BanRecordPage 是分页结果。
type BanRecordPage struct {
	Total int64            `json:"total"`
	Items []*UserBanRecord `json:"items"`
}
