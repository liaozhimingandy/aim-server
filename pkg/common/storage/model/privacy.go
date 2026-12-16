package model

import "time"

// PrivacySetting 是用户侧的隐私设置，目前只有陌生人消息策略。
type PrivacySetting struct {
	UserID             string    `bson:"user_id"`
	StrangerMsgPolicy  int32     `bson:"stranger_msg_policy"`
	CreateTime         time.Time `bson:"create_time"`
	UpdateTime         time.Time `bson:"update_time"`
}

// StrangerMsgRequest 记录非好友之间的私聊请求状态与已发送条数。
type StrangerMsgRequest struct {
	FromUserID string    `bson:"from_user_id"`
	ToUserID   string    `bson:"to_user_id"`
	Status     int32     `bson:"status"`
	MsgCount   int32     `bson:"msg_count"`
	CreateTime time.Time `bson:"create_time"`
	UpdateTime time.Time `bson:"update_time"`
}