package rtc

import (
	"context"
	"time"
)

// 群通话 WebSocket 事件名。全部复用 AIM 现有 IM WebSocket（BusinessNotification），
// 不新建 RTC 长连接；客户端按 EventID 去重，丢事件可通过 get_group_call_state 恢复。
const (
	GroupEventIncoming           = "rtc.group.incoming"            // 群内出现新的群通话（广播给其他群成员）
	GroupEventInvited            = "rtc.group.invited"             // 指定成员被邀请加入
	GroupEventAccepted           = "rtc.group.accepted"            // 某成员接受了邀请
	GroupEventRejected           = "rtc.group.rejected"            // 某成员拒绝了邀请
	GroupEventParticipantJoined  = "rtc.group.participant_joined"  // 某成员进入媒体房间（占用名额）
	GroupEventParticipantLeft    = "rtc.group.participant_left"    // 某成员离开（释放名额）
	GroupEventParticipantRemoved = "rtc.group.participant_removed" // 某成员被管理员移除/因退群移除
	GroupEventFull               = "rtc.group.full"                // 人数已满，某成员被拒绝加入
	GroupEventEnded              = "rtc.group.ended"               // 整场群通话结束
	GroupEventStateChanged       = "rtc.group.state_changed"       // 成员状态变化（连接断开/重连/邀请超时等）
)

// GroupCallEvent 是群通话事件载荷。事件顺序规则：
// 同一 call_id 内以服务端状态机推进顺序为准（timestamp 单调递增产生，EventID 唯一），
// 客户端按 EventID 去重后，以服务端状态查询（GetGroupCallState）作为最终权威。
type GroupCallEvent struct {
	EventID          string `json:"eventID"`
	CallID           string `json:"callID"`
	GroupID          string `json:"groupID"`
	EventType        string `json:"eventType"`
	CallType         int16  `json:"callType,omitempty"`
	InitiatorID      string `json:"initiatorID,omitempty"`
	UserID           string `json:"userID,omitempty"`           // 事件主体用户（被邀请者/加入者/离开者）
	DeviceID         string `json:"deviceID,omitempty"`         // 适用时的事件主体设备
	State            int16  `json:"state"`                      // 群通话业务状态：1 active / 4 ended
	ParticipantState int16  `json:"participantState,omitempty"` // 事件主体的成员状态
	Participants     int    `json:"participants"`               // 当前占名额的用户数（joined + disconnected）
	MaxParticipants  int    `json:"maxParticipants"`
	Reason           string `json:"reason,omitempty"`
	Timestamp        int64  `json:"timestamp"`
}

// GroupNotifier 把群通话事件投递到 AIM 现有长连接体系（复用 BusinessNotification）。
type GroupNotifier interface {
	NotifyGroupCallEvent(ctx context.Context, recvUserID string, event GroupCallEvent) error
}

// SetGroupNotifier 注入群通话事件投递器。
func (s *Service) SetGroupNotifier(n GroupNotifier) { s.groupNotifier = n }

// groupEvent 是可选的广播范围与计数字段。
type groupEvent struct {
	eventType     string
	subjectUserID string
	deviceID      string
	state         GroupMemberState
	reason        string
	// occupied 为当前占名额人数；<0 表示由 emit 内部读库计算。
	occupied int
	// recipients 为空表示广播给当前群全体成员。
	recipients []string
}

// emitGroupEvent 组装事件并异步投递给接收者。投递失败不影响状态机，
// 客户端重连后可通过 GetGroupCallState 恢复权威状态。
func (s *Service) emitGroupEvent(ctx context.Context, call *GroupCall, in groupEvent) {
	if s.groupNotifier == nil || call == nil {
		return
	}
	occupied := in.occupied
	if occupied < 0 && s.db != nil {
		if n, err := countOccupiedGroupMembersFrom(ctx, s.db.Pool, call.CallID, ""); err == nil {
			occupied = n
		}
	}
	recipients := in.recipients
	if len(recipients) == 0 {
		recipients = s.groupMemberIDs(ctx, call.GroupID)
	}
	if len(recipients) == 0 {
		return
	}
	now := time.Now().UnixMilli()
	ev := GroupCallEvent{
		EventID:          call.CallID + ":" + in.eventType + ":" + in.subjectUserID + ":" + itoa64(now),
		CallID:           call.CallID,
		GroupID:          call.GroupID,
		EventType:        in.eventType,
		CallType:         call.CallType,
		InitiatorID:      call.InitiatorID,
		UserID:           in.subjectUserID,
		DeviceID:         in.deviceID,
		State:            int16(call.State),
		ParticipantState: int16(in.state),
		Participants:     occupied,
		MaxParticipants:  call.MaxParticipants,
		Reason:           in.reason,
		Timestamp:        now,
	}
	for _, uid := range recipients {
		uid := uid
		go func() {
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.groupNotifier.NotifyGroupCallEvent(cctx, uid, ev)
		}()
	}
}

func itoa64(v int64) string {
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
