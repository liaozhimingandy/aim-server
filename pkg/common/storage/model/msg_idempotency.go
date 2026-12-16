package model

// MsgIdempotency 记录 (conversation_id + sender_id + client_msg_id) 的幂等状态。
// 状态机：RESERVED -> SEQ_ASSIGNED -> PERSISTED。
// _id 即幂等业务键，唯一索引由 _id 天然保证。
type MsgIdempotency struct {
	Key            string `bson:"_id"`
	ConversationID string `bson:"conversation_id"`
	SenderID       string `bson:"sender_id"`
	ClientMsgID    string `bson:"client_msg_id"`
	ServerMsgID    string `bson:"server_msg_id"`
	SendTime       int64  `bson:"send_time"`
	Seq            int64  `bson:"seq"`
	Status         string `bson:"status"`
	CreateTime     int64  `bson:"create_time"`
	UpdateTime     int64  `bson:"update_time"`
}

// MsgIdempotencyTableName 是幂等集合名。
const MsgIdempotencyTableName = "msg_idempotency"

const (
	MsgIdempotencyStatusReserved    = "RESERVED"
	MsgIdempotencyStatusSeqAssigned = "SEQ_ASSIGNED"
	MsgIdempotencyStatusPersisted   = "PERSISTED"
)

// TableName 返回集合名。
func (*MsgIdempotency) TableName() string {
	return MsgIdempotencyTableName
}
