package database

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

// Ephemeral 是「阅后即焚 / 消息自动销毁」的存储接口。
//
// 职责边界：
//   - 会话策略（im_conversation_lifecycle_policy）
//   - 消息生命周期（im_message_lifecycle）
//   - 群聊逐成员阅读生命周期（im_message_lifecycle_receipt）
//   - 一次性媒体消费（im_media_view_once）
//
// 消息正文本身不在这里，正文清除走 im_message（PurgeMessageContent）。
// 所有方法必须是幂等的：过期任务、阅读事件都可能被重复投递。
type Ephemeral interface {
	// GetPolicy 返回会话策略；不存在时返回 mode=none、version=0 的默认策略。
	GetPolicy(ctx context.Context, conversationID string) (*model.LifecyclePolicy, error)
	// SetPolicy 写入会话策略并把 policy_version 加一（策略版本必须单调递增，
	// 这样每条消息都能记录自己是按哪一版策略发送的）。
	SetPolicy(ctx context.Context, conversationID, mode string, durationSeconds int32, updatedBy string) (*model.LifecyclePolicy, error)

	// CreateLifecycle 写入一条消息的生命周期记录，重复写入不会覆盖已有记录。
	CreateLifecycle(ctx context.Context, rec *model.LifecycleRecord) error
	// GetLifecycle 读取单条消息生命周期；不存在返回 nil, nil。
	GetLifecycle(ctx context.Context, messageID string) (*model.LifecycleRecord, error)
	// GetLifecycleByMessageIDs 批量读取，返回 message_id -> 记录。
	GetLifecycleByMessageIDs(ctx context.Context, messageIDs []string) (map[string]*model.LifecycleRecord, error)

	// MarkReadSingle 在单聊里记录首次阅读并算出 expire_at。
	// firstRead=false 表示之前已经读过，调用方不应重复计时。
	MarkReadSingle(ctx context.Context, messageID string, readAt time.Time, expireAt time.Time) (rec *model.LifecycleRecord, firstRead bool, err error)
	// MarkReadReceipt 在群聊里记录某个成员的首次阅读（每成员独立计时）。
	MarkReadReceipt(ctx context.Context, messageID, conversationID, userID string, readAt, expireAt time.Time) (firstRead bool, err error)

	// ClaimDueLifecycles 批量领取已到期的消息（SKIP LOCKED，多实例并发安全），
	// 领取即把状态推进到 expired，返回需要清除正文的消息。
	ClaimDueLifecycles(ctx context.Context, limit int, now time.Time) ([]*model.LifecycleRecord, error)
	// ClaimDueGroupReceipts 领取已到期的群聊成员生命周期，返回
	// 「全部成员都已过期」因而可以整体清除正文的消息。
	ClaimDueGroupReceipts(ctx context.Context, limit int, now time.Time) ([]*model.LifecycleRecord, error)

	// PurgeMessageContent 清除消息正文与敏感扩展，保留消息身份、序号与过期状态。
	PurgeMessageContent(ctx context.Context, messageID string, now time.Time) error
	// MarkPurged 把生命周期记录标记为 purged（正文已经清除）。
	MarkPurged(ctx context.Context, messageID string, now time.Time) error

	// OpenViewOnce 记录一次性媒体被某个接收者首次打开，返回 (是否首次, 记录)。
	OpenViewOnce(ctx context.Context, messageID, conversationID, userID string, now time.Time, ttl time.Duration) (*ViewOnceRecord, bool, error)
	// GetViewOnce 读取某条消息的一次性查看记录（用于展示已打开状态）。
	GetViewOnce(ctx context.Context, messageID string) ([]*ViewOnceRecord, error)
	// StashViewOncePayload 把一次性媒体的真实正文存进保险箱（消息行里只留占位符），
	// 只有首次被批准的打开请求才能取回一次。
	StashViewOncePayload(ctx context.Context, messageID, content string) error
	// LoadViewOncePayload 取保险箱里的真实正文；不存在返回空串。
	LoadViewOncePayload(ctx context.Context, messageID string) (string, error)
	// GetMessageSender 返回消息发送者 user_id。
	// 一次性查看要豁免发送方本人的额度，同时也能顺手校验「这条消息确实属于这个会话」。
	GetMessageSender(ctx context.Context, messageID string) (senderID, conversationID string, err error)

	// ReconcileLifecycles 从 im_message.ex 里补齐缺失的生命周期行，
	// 用于 msgtransfer 落库后进程崩溃这类「消息在、索引行不在」的恢复场景。
	ReconcileLifecycles(ctx context.Context, since time.Time, limit int) (int, error)
}

// ViewOnceRecord 是一次性媒体消费记录。
type ViewOnceRecord struct {
	MessageID      string     `json:"message_id"`
	ConversationID string     `json:"conversation_id"`
	UserID         string     `json:"user_id"`
	OpenedAt       time.Time  `json:"opened_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	AccessStatus   string     `json:"access_status"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
}
