package database

import (
	"context"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/model"
)

// MsgIdempotency 提供 ClientMsgID 幂等状态读写。
// 业务键固定为 conversation_id + sender_id + client_msg_id。
type MsgIdempotency interface {
	// Reserve 抢占一次发送请求：
	//   返回现有记录 + created=false 表示该 ClientMsgID 已被处理（或正在处理），调用方应直接返回已记录的 serverMsgID；
	//   返回新记录 + created=true 表示本次请求获得处理权。
	Reserve(ctx context.Context, conversationID, senderID, clientMsgID, serverMsgID string, sendTime int64) (record *model.MsgIdempotency, created bool, err error)
	// Get 读取幂等记录，不存在返回 (nil, nil)。
	Get(ctx context.Context, conversationID, senderID, clientMsgID string) (*model.MsgIdempotency, error)
	// SetSeq 记录已分配的消息 seq，并把状态推进到 SEQ_ASSIGNED。
	SetSeq(ctx context.Context, conversationID, senderID, clientMsgID string, seq int64) error
	// Release 在 Kafka 生产失败时释放本次 RESERVED 占位，允许后续重试重新生产。
	// 仅当记录仍为 RESERVED 且 serverMsgID 与本次请求一致时才删除。
	Release(ctx context.Context, conversationID, senderID, clientMsgID, serverMsgID string) error
	// MarkPersisted 标记消息已写入持久化存储。
	MarkPersisted(ctx context.Context, conversationID, senderID, clientMsgID string) error
	// IdempotencyKey 返回业务键字符串，供日志与排障使用。
	IdempotencyKey(conversationID, senderID, clientMsgID string) string
}
