package rtc

import (
	"context"
	"encoding/json"

	"github.com/aim-im/aim-protocol/constant"
)

// 通话记录消息的最终状态。这些是业务语义值，不是 RTC 内部状态编号：
// 客户端只需要认识 completed/cancelled/rejected/missed/failed，
// 不依赖服务端状态机编号，服务端改状态编号也不会影响已入库的历史消息。
const (
	CallRecordStatusCompleted = "completed" // 已接通并正常结束
	CallRecordStatusCancelled = "cancelled" // 未接通前主叫取消
	CallRecordStatusRejected  = "rejected"  // 被叫明确拒绝
	CallRecordStatusMissed    = "missed"    // 无人接听，振铃超时
	CallRecordStatusFailed    = "failed"    // 建立过程不可恢复失败
)

const (
	CallRecordTypeAudio = "audio"
	CallRecordTypeVideo = "video"
)

// CallRecordParticipant 是群通话记录里的参与者条目（单聊记录不使用）。
type CallRecordParticipant struct {
	UserID   string `json:"userID"`
	DeviceID string `json:"deviceID,omitempty"`
	JoinedAt int64  `json:"joinedAt,omitempty"`
	LeftAt   int64  `json:"leftAt,omitempty"`
}

// CallRecord 是通话记录消息的 content（JSON）。
// 字段命名沿用 AIM 协议习惯（callID/userID 风格），不暴露内部状态编号。
// GroupID / Participants 仅群通话记录填充，单聊记录 omitempty 不输出，保持第三阶段格式不变。
type CallRecord struct {
	CallID           string                  `json:"callID"`
	CallType         string                  `json:"callType"` // audio / video
	Status           string                  `json:"status"`   // completed/cancelled/rejected/missed/failed
	InitiatorID      string                  `json:"initiatorID"`
	CallerDeviceID   string                  `json:"callerDeviceID,omitempty"`
	ReceiverID       string                  `json:"receiverID,omitempty"`
	ReceiverDeviceID string                  `json:"receiverDeviceID,omitempty"`
	GroupID          string                  `json:"groupID,omitempty"`
	Participants     []CallRecordParticipant `json:"participants,omitempty"`
	StartedAt        int64                   `json:"startedAt,omitempty"`
	EndedAt          int64                   `json:"endedAt,omitempty"`
	Duration         int64                   `json:"duration"` // 秒，未接通为 0
	EndReason        string                  `json:"endReason,omitempty"`
}

// RecordStatus 把 RTC 终态映射为对外通话状态。
//
// 关键区别：
//   - 振铃超时是"未接听"，映射 missed，不能落成 completed；
//   - 已接通后挂断才是 completed；
//   - 振铃阶段主叫挂断（state=ended 且没有 answered_time）属于"取消"，
//     与主叫调用 cancel_call 的语义一致，统一映射 cancelled。
func (c *Call) RecordStatus() string {
	switch c.State {
	case StateRejected:
		return CallRecordStatusRejected
	case StateCancelled:
		return CallRecordStatusCancelled
	case StateEnded:
		if c.AnsweredTime > 0 {
			return CallRecordStatusCompleted
		}
		return CallRecordStatusCancelled
	case StateFailed:
		if c.EndReason == "timeout" {
			return CallRecordStatusMissed
		}
		return CallRecordStatusFailed
	default:
		return ""
	}
}

// RecordType 返回 audio / video。
func (c *Call) RecordType() string {
	if c.CallType == CallTypeVideo {
		return CallRecordTypeVideo
	}
	return CallRecordTypeAudio
}

// RecordContentType 返回落库用的 contentType（123 语音 / 124 视频）。
func (c *Call) RecordContentType() int32 {
	if c.CallType == CallTypeVideo {
		return constant.VideoCall
	}
	return constant.VoiceCall
}

// RecordDuration 计算实际通话时长（秒）。未接通或时间不完整时为 0。
func (c *Call) RecordDuration() int64 {
	if c.AnsweredTime <= 0 || c.EndTime <= c.AnsweredTime {
		return 0
	}
	return (c.EndTime - c.AnsweredTime) / 1000
}

// CallRecordID 是通话记录消息的稳定 ClientMsgID。
// 由 call_id 派生，天然提供数据库级唯一：同一通话无论重试多少次，
// (conversation_id, sender_id, client_msg_id) 唯一约束只会允许一条消息落库。
func CallRecordID(callID string) string {
	return "rtc_call_record_" + callID
}

// BuildCallRecord 把终态通话转成消息 content。
func BuildCallRecord(c *Call) *CallRecord {
	return &CallRecord{
		CallID:           c.CallID,
		CallType:         c.RecordType(),
		Status:           c.RecordStatus(),
		InitiatorID:      c.CallerID,
		CallerDeviceID:   c.CallerDevice,
		ReceiverID:       c.CalleeID,
		ReceiverDeviceID: c.CalleeDevice,
		StartedAt:        c.AnsweredTime,
		EndedAt:          c.EndTime,
		Duration:         c.RecordDuration(),
		EndReason:        c.EndReason,
	}
}

// CallRecordMessage 是交给 IM 消息发送链路的完整载荷。
// rtc 包只负责内容与路由语义，真正写库/分配 Seq/推送由现有消息服务完成。
type CallRecordMessage struct {
	CallID      string
	ContentType int32
	SendID      string // 主叫（群通话为发起者）：会话成员看到同一条记录，发送方固定为主叫
	RecvID      string
	// GroupID 非空表示这是群通话记录：投递到群会话 sg_<groupID>（SessionType=GroupChatType），
	// RecvID 必须为空；为空时是第三阶段的单聊通话记录。
	GroupID     string
	ClientMsgID string
	SendTime    int64
	Content     []byte
}

// BuildCallRecordMessage 生成待发送的通话记录消息。
func BuildCallRecordMessage(c *Call) (*CallRecordMessage, error) {
	content, err := json.Marshal(BuildCallRecord(c))
	if err != nil {
		return nil, err
	}
	sendTime := c.EndTime
	if sendTime <= 0 {
		sendTime = c.UpdateTime
	}
	return &CallRecordMessage{
		CallID:      c.CallID,
		ContentType: c.RecordContentType(),
		SendID:      c.CallerID,
		RecvID:      c.CalleeID,
		ClientMsgID: CallRecordID(c.CallID),
		SendTime:    sendTime,
		Content:     content,
	}, nil
}

// CallRecordWriter 把通话记录写入 AIM IM 消息体系。
// 实现必须走现有 SendMsg（持久化 + Seq + Kafka + 推送 + 离线 + 会话更新），
// 不能在 RTC 里另建一套存储或推送。
type CallRecordWriter interface {
	WriteCallRecord(ctx context.Context, msg *CallRecordMessage) (messageID string, err error)
}
