package rtc

import (
	"context"
	"time"
)

// CallEvent 是推送给客户端的一等通话事件。EventID 由服务端生成且可重复计算，
// 客户端按 EventID 去重即可，不需要额外的序号。
type CallEvent struct {
	EventID      string `json:"eventID"`
	Event        string `json:"event"`
	CallID       string `json:"callID"`
	RoomName     string `json:"roomName,omitempty"`
	CallType     int16  `json:"callType"`
	CallerID     string `json:"callerID"`
	CalleeID     string `json:"calleeID"`
	CallerDevice string `json:"callerDevice,omitempty"`
	CalleeDevice string `json:"calleeDevice,omitempty"`
	State        int16  `json:"state"`
	Reason       string `json:"reason,omitempty"`
	Timestamp    int64  `json:"timestamp"`
}

// Notifier 把通话事件投递到 AIM 现有长连接体系（BusinessNotification），
// 不新建第二套推送通道。投递失败不影响状态机，客户端重连后用状态查询兜底。
type Notifier interface {
	NotifyCallEvent(ctx context.Context, recvUserID string, event CallEvent) error
}

func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

func eventID(call *Call, event string) string {
	return call.CallID + ":" + event + ":" + itoa(int(call.State))
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var digits [8]byte
	i := len(digits)
	for v > 0 {
		i--
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	return string(digits[i:])
}

// emit 向通话双方异步投递同一事件。双方都收到是有意的：主叫需要看到 accepted/ended，
// 被叫需要看到 cancelled/ended，客户端按 EventID 去重。
func (s *Service) emit(call *Call, event, reason string) {
	s.emitDirected(call, event, reason, []string{call.CallerID, call.CalleeID})
}

// emitDirected 只向指定用户投递事件。主叫/被叫的语义不同时（incoming vs outgoing）
// 用这个入口，避免主叫收到「来电」。
func (s *Service) emitDirected(call *Call, event, reason string, userIDs []string) {
	if s.notifier == nil || call == nil {
		return
	}
	ev := CallEvent{
		EventID:      eventID(call, event),
		Event:        event,
		CallID:       call.CallID,
		RoomName:     call.RoomName,
		CallType:     call.CallType,
		CallerID:     call.CallerID,
		CalleeID:     call.CalleeID,
		CallerDevice: call.CallerDevice,
		CalleeDevice: call.CalleeDevice,
		State:        int16(call.State),
		Reason:       reason,
		Timestamp:    time.Now().UnixMilli(),
	}
	for _, userID := range userIDs {
		userID := userID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.notifier.NotifyCallEvent(ctx, userID, ev)
		}()
	}
}
