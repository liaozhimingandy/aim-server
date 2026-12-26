package model

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/errs"
)

// 消息生命周期模式（Ephemeral Messages）。
//
// none       普通消息，不销毁
// after_send 服务端确认发送成功后开始倒计时
// after_read 接收方首次真实阅读后开始倒计时（群聊为每个成员各自计时）
// view_once  一次性查看（仅图片/视频/语音/文件），与倒计时是两种不同模式
const (
	LifecycleModeNone      = "none"
	LifecycleModeAfterSend = "after_send"
	LifecycleModeAfterRead = "after_read"
	LifecycleModeViewOnce  = "view_once"
)

const (
	LifecycleStatusActive  = "active"
	LifecycleStatusExpired = "expired"
	LifecycleStatusPurged  = "purged"
)

// ExLifecycleKey 是生命周期快照在 MsgData.Ex（JSON 对象）里的键名。
// 沿用 ex 这个既有扩展通道，避免为「阅后即焚」新增 ContentType 或改动 proto。
const ExLifecycleKey = "lifecycle"

// after_send 允许的倒计时：24 小时 / 7 天 / 30 天。
var AllowAfterSendDurations = map[int32]bool{24 * 3600: true, 7 * 24 * 3600: true, 30 * 24 * 3600: true}

// after_read 允许的倒计时：5 秒 / 30 秒 / 1 分钟 / 5 分钟。
var AllowAfterReadDurations = map[int32]bool{5: true, 30: true, 60: true, 300: true}

// LifecycleSnapshot 是「发送时定死」的生命周期快照。
//
// 快照一旦生成不再变更策略参数（policy_version/duration/mode 都是不可变的），
// 之后只有 status / expire_at / read_at 会随事件推进，这样可以保证
// 「修改会话策略不会延长已经开始计时的消息」。
type LifecycleSnapshot struct {
	Mode            string `json:"mode"`
	DurationSeconds int32  `json:"duration_seconds"`
	PolicyVersion   int32  `json:"policy_version"`
	ViewOnce        bool   `json:"view_once"`
	Status          string `json:"status"`
	// ExpireAt 为 null 表示「尚未开始计时」（after_read 未读）。
	ExpireAt *time.Time `json:"expire_at,omitempty"`
	ReadAt   *time.Time `json:"read_at,omitempty"`
}

// IsEphemeral 判断是否真的需要销毁。
func (s *LifecycleSnapshot) IsEphemeral() bool {
	if s == nil {
		return false
	}
	return s.Mode == LifecycleModeAfterSend || s.Mode == LifecycleModeAfterRead || s.ViewOnce
}

// NormalizePolicy 校验并归一化一条策略。
func NormalizePolicy(mode string, duration int32) (string, int32, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case LifecycleModeNone:
		return LifecycleModeNone, 0, nil
	case LifecycleModeAfterSend:
		if !AllowAfterSendDurations[duration] {
			return "", 0, errs.ErrArgs.WrapMsg("unsupported after_send duration", "duration", duration)
		}
		return mode, duration, nil
	case LifecycleModeAfterRead:
		if !AllowAfterReadDurations[duration] {
			return "", 0, errs.ErrArgs.WrapMsg("unsupported after_read duration", "duration", duration)
		}
		return mode, duration, nil
	case LifecycleModeViewOnce:
		return mode, 0, nil
	default:
		return "", 0, errs.ErrArgs.WrapMsg("unsupported lifecycle mode", "mode", mode)
	}
}

// ParseLifecycleFromEx 从消息 ex（JSON 对象字符串）里取出生命周期快照。
// 兼容三种历史形态：空串、非对象 JSON、没有 lifecycle 键。
func ParseLifecycleFromEx(ex string) (*LifecycleSnapshot, map[string]any) {
	ex = strings.TrimSpace(ex)
	if ex == "" {
		return nil, map[string]any{}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(ex), &obj); err != nil || obj == nil {
		return nil, map[string]any{}
	}
	raw, ok := obj[ExLifecycleKey]
	if !ok {
		return nil, obj
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, obj
	}
	var snap LifecycleSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil, obj
	}
	if snap.Mode == "" {
		return nil, obj
	}
	if snap.Status == "" {
		snap.Status = LifecycleStatusActive
	}
	return &snap, obj
}

// AttachLifecycleToEx 把生命周期快照写进 ex，保留 ex 里已有的其它键。
func AttachLifecycleToEx(ex string, snap *LifecycleSnapshot) (string, error) {
	_, obj := ParseLifecycleFromEx(ex)
	if obj == nil {
		obj = map[string]any{}
	}
	if snap == nil {
		delete(obj, ExLifecycleKey)
	} else {
		obj[ExLifecycleKey] = snap
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ex, errs.Wrap(err)
	}
	return string(b), nil
}

// ComputeExpireAt 计算过期时间。
//   - after_send：从现在开始
//   - after_read：从现在开始（调用方必须在真实阅读时调用）
func ComputeExpireAt(mode string, duration int32, from time.Time) *time.Time {
	if duration <= 0 {
		return nil
	}
	switch mode {
	case LifecycleModeAfterSend, LifecycleModeAfterRead:
		t := from.Add(time.Duration(duration) * time.Second).UTC()
		return &t
	default:
		return nil
	}
}

// LifecyclePolicy 是会话级策略。
type LifecyclePolicy struct {
	ConversationID  string    `json:"conversation_id"`
	Mode            string    `json:"mode"`
	DurationSeconds int32     `json:"duration_seconds"`
	PolicyVersion   int32     `json:"policy_version"`
	UpdatedBy       string    `json:"updated_by"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// LifecycleRecord 是一条消息的生命周期记录（im_message_lifecycle）。
type LifecycleRecord struct {
	MessageID       string     `json:"message_id"`
	ConversationID  string     `json:"conversation_id"`
	Seq             int64      `json:"seq"`
	Mode            string     `json:"mode"`
	DurationSeconds int32      `json:"duration_seconds"`
	PolicyVersion   int32      `json:"policy_version"`
	ViewOnce        bool       `json:"view_once"`
	Status          string     `json:"status"`
	ReadAt          *time.Time `json:"read_at,omitempty"`
	ExpireAt        *time.Time `json:"expire_at,omitempty"`
	ExpiredAt       *time.Time `json:"expired_at,omitempty"`
	ContentPurged   bool       `json:"content_purged"`
}

// Snapshot 把记录转成下发给客户端的快照。
func (r *LifecycleRecord) Snapshot() *LifecycleSnapshot {
	if r == nil {
		return nil
	}
	return &LifecycleSnapshot{
		Mode:            r.Mode,
		DurationSeconds: r.DurationSeconds,
		PolicyVersion:   r.PolicyVersion,
		ViewOnce:        r.ViewOnce,
		Status:          r.Status,
		ExpireAt:        r.ExpireAt,
		ReadAt:          r.ReadAt,
	}
}
