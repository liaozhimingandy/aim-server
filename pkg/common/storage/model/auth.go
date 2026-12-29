package model

import (
	"errors"
	"time"
)

// 认证域的存储层语义错误：由 model 统一声明，pg 实现与业务层共同引用，
// 避免业务层为了判断「未找到」而依赖具体数据库实现。
var (
	ErrNotFound           = errors.New("model: record not found")
	ErrRefreshTokenReused = errors.New("model: refresh token already used")
	ErrStateConflict      = errors.New("model: state transition conflict")
)

// 设备类型与状态常量：与迁移 0012 的 check 约束保持一致。
const (
	DeviceTypeAndroid = "android"
	DeviceTypeIOS     = "ios"
	DeviceTypeWeb     = "web"
	DeviceTypeDesktop = "desktop"

	DeviceStatusActive  = "active"
	DeviceStatusRevoked = "revoked"

	SessionStatusActive  = "active"
	SessionStatusRevoked = "revoked"
	SessionStatusExpired = "expired"

	QRStatusWaiting   = "WAITING"
	QRStatusScanned   = "SCANNED"
	QRStatusConfirmed = "CONFIRMED"
	QRStatusCompleted = "COMPLETED"
	QRStatusRejected  = "REJECTED"
	QRStatusExpired   = "EXPIRED"
	QRStatusCancelled = "CANCELLED"
)

// Device 是 AIM 的独立设备模型（不再是 user.ex 里的字符串）。
// DeviceID 由客户端生成并持久化，全局唯一；一台设备同一时间只绑定一个有效用户。
type Device struct {
	ID           string
	UserID       string
	DeviceID     string
	DeviceType   string
	DeviceName   string
	Platform     string
	OSVersion    string
	AppVersion   string
	Status       string
	FirstLoginAt time.Time
	LastLoginAt  time.Time
	LastActiveAt time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// DeviceOwnershipChange 描述同一 device_id 从一个用户切换到另一个用户时的原子结果：
// 旧用户在该设备上的会话与 Refresh Token 已在同一存储事务中撤销，业务层据此补吊销缓存并踢下线。
// 设备允许切换账号，但同一时间只保留当前登录用户这一条有效归属。
type DeviceOwnershipChange struct {
	PreviousDevice    *Device
	RevokedSessionIDs []string
}

// IsMobile 表示该设备类型是否允许直接使用 Logto 登录。
func (d *Device) IsMobile() bool {
	return d.DeviceType == DeviceTypeAndroid || d.DeviceType == DeviceTypeIOS
}

// AuthSession 是 AIM 会话：一个设备的一次登录。
// AIM Access Token 的 session_id 声明指向这里，撤销设备即撤销其全部会话。
type AuthSession struct {
	ID            string
	UserID        string
	DeviceID      string
	Platform      string
	Status        string
	CreatedAt     time.Time
	LastRefreshAt *time.Time
	ExpiresAt     time.Time
	RevokedAt     *time.Time
	RevokeReason  string
}

// RefreshToken 只保存 SHA-256 哈希；明文只在签发那一刻返回给客户端一次。
type RefreshToken struct {
	ID           string
	SessionID    string
	UserID       string
	DeviceID     string
	TokenHash    string
	IssuedAt     time.Time
	ExpiresAt    time.Time
	UsedAt       *time.Time
	RotatedTo    string
	RevokedAt    *time.Time
	RevokeReason string
}

// QRLogin 是 Web/Desktop 扫码登录状态机的一条记录。
type QRLogin struct {
	QRLoginID      string
	Ticket         string
	Status         string
	UserID         string
	PollSecretHash string
	DeviceID       string
	DeviceType     string
	DeviceName     string
	Platform       string
	OSVersion      string
	AppVersion     string
	IP             string
	ClientUA       string
	SessionID      string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	ScannedAt      *time.Time
	ConfirmedAt    *time.Time
	CompletedAt    *time.Time
	RejectedAt     *time.Time
	CancelledAt    *time.Time
	ClaimedAt      *time.Time
}

// UserSettings 是保存在 im_user.ex 扩展字段里的多端同步配置。
//
// ex 本身保留为 JSON 对象，其余业务写入的字段原样保留；
// settings 仅是其中一个命名空间，避免覆盖已有扩展信息。
type UserSettings struct {
	Version   int            `json:"version"`
	UpdatedAt int64          `json:"updated_at"`
	Values    map[string]any `json:"values"`
}

// DeviceEvent 是账号内设备登录/退出事件的推送载荷（BusinessNotification key=auth.device）。
type DeviceEvent struct {
	EventID    string `json:"eventID"`
	Action     string `json:"action"` // login | revoked | logout_all
	DeviceID   string `json:"device_id"`
	DeviceType string `json:"device_type"`
	DeviceName string `json:"device_name"`
	Platform   string `json:"platform"`
	OSVersion  string `json:"os_version,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	Timestamp  int64  `json:"timestamp"`
}
