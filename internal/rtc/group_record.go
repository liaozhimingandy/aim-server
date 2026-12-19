package rtc

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// RecordStatus 把群通话终态映射为对外状态（与第三阶段单聊记录保持同一套语义值）：
//   - 有成员真正加入过媒体房间（started_time > 0）并结束 → completed；
//   - 从没有人加入就结束：超时 → missed，其余（发起者主动结束/全部离开）→ cancelled。
func (c *GroupCall) RecordStatus() string {
	if c.State != GroupCallStateEnded {
		return ""
	}
	if c.StartedTime > 0 {
		return CallRecordStatusCompleted
	}
	if c.EndReason == "timeout" {
		return CallRecordStatusMissed
	}
	return CallRecordStatusCancelled
}

// RecordType 返回 audio / video。
func (c *GroupCall) RecordType() string {
	if c.CallType == CallTypeVideo {
		return CallRecordTypeVideo
	}
	return CallRecordTypeAudio
}

// RecordContentType 返回落库用的 contentType（沿用 123 语音 / 124 视频；
// 群会话与单聊会话由 SessionType + conversation_id(sg_/si_) 自然区分）。
func (c *GroupCall) RecordContentType() int32 {
	if c.CallType == CallTypeVideo {
		return constant.VideoCall
	}
	return constant.VoiceCall
}

// RecordDuration 计算实际通话时长（秒）：从首个其他成员加入（started_time）到结束。
func (c *GroupCall) RecordDuration() int64 {
	if c.StartedTime <= 0 || c.EndTime <= c.StartedTime {
		return 0
	}
	return (c.EndTime - c.StartedTime) / 1000
}

// BuildGroupCallRecord 把终态群通话与成员记录组装为消息 content。
// participants 包含所有真正加入过媒体房间的成员（joined_at > 0），按加入时间排序。
func BuildGroupCallRecord(c *GroupCall, members []*GroupMember) *CallRecord {
	rec := &CallRecord{
		CallID:      c.CallID,
		CallType:    c.RecordType(),
		Status:      c.RecordStatus(),
		InitiatorID: c.InitiatorID,
		GroupID:     c.GroupID,
		StartedAt:   c.StartedTime,
		EndedAt:     c.EndTime,
		Duration:    c.RecordDuration(),
		EndReason:   c.EndReason,
	}
	parts := make([]CallRecordParticipant, 0, len(members))
	for _, m := range members {
		if m.JoinedAt <= 0 {
			continue
		}
		parts = append(parts, CallRecordParticipant{
			UserID:   m.UserID,
			DeviceID: m.DeviceID,
			JoinedAt: m.JoinedAt,
			LeftAt:   m.LeftAt,
		})
	}
	sort.SliceStable(parts, func(i, j int) bool {
		if parts[i].JoinedAt != parts[j].JoinedAt {
			return parts[i].JoinedAt < parts[j].JoinedAt
		}
		return parts[i].UserID < parts[j].UserID
	})
	rec.Participants = parts
	return rec
}

// BuildGroupCallRecordMessage 生成待写入 IM 的群通话记录消息。
// 会话：GroupChatType + GroupID → sg_<groupID>；发送方固定为发起者（SysMsgType）；
// ClientMsgID = "rtc_call_record_<call_id>"，由 messages 唯一约束提供数据库级幂等。
func BuildGroupCallRecordMessage(c *GroupCall, members []*GroupMember) (*CallRecordMessage, error) {
	content, err := json.Marshal(BuildGroupCallRecord(c, members))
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
		SendID:      c.InitiatorID,
		RecvID:      "",
		GroupID:     c.GroupID,
		ClientMsgID: CallRecordID(c.CallID),
		SendTime:    sendTime,
		Content:     content,
	}, nil
}

// dispatchGroupCallRecord 把一条已终结的群通话写成一条正式群聊消息并回写消息状态。
// 幂等：ClientMsgID 由 call_id 派生 + messages 唯一约束 + rtc_group_calls.msg_status
// 只允许 PENDING→CREATED；重试只会拿回首次的 serverMsgID，不会二次分配 Seq。
func (s *Service) dispatchGroupCallRecord(ctx context.Context, call *GroupCall) {
	if s.records == nil || s.db == nil {
		return
	}
	if call.RecordStatus() == "" || call.MsgStatus != msgStatusPending {
		return
	}
	members, err := listGroupMembersFrom(ctx, s.db.Pool, call.CallID)
	if err != nil {
		log.ZWarn(ctx, "load group call members for record failed", err, "callID", call.CallID)
		return
	}
	msg, err := BuildGroupCallRecordMessage(call, members)
	if err != nil {
		log.ZWarn(ctx, "build group call record message failed", err, "callID", call.CallID)
		return
	}
	sendCtx := mcontext.SetOperationID(context.Background(), "rtc-group-call-record-"+call.CallID)
	sendCtx, cancel := context.WithTimeout(sendCtx, 15*time.Second)
	defer cancel()
	messageID, err := s.records.WriteCallRecord(sendCtx, msg)
	if err != nil {
		log.ZWarn(ctx, "write group call record message failed, will retry in sweep", err,
			"callID", call.CallID, "groupID", call.GroupID, "clientMsgID", msg.ClientMsgID)
		s.bumpGroupCallRecordAttempts(call.CallID)
		return
	}
	if _, err := s.db.Pool.Exec(sendCtx, `
		UPDATE rtc_group_calls
		   SET msg_status = $2, message_id = $3, message_time = $4
		 WHERE call_id = $1 AND msg_status = $5`,
		call.CallID, msgStatusCreated, messageID, msg.SendTime, msgStatusPending); err != nil {
		log.ZWarn(ctx, "mark group call record message created failed", err,
			"callID", call.CallID, "messageID", messageID)
		return
	}
	log.ZInfo(ctx, "group call record message created", "callID", call.CallID, "groupID", call.GroupID,
		"messageID", messageID, "status", BuildGroupCallRecord(call, members).Status, "contentType", msg.ContentType)
}

func (s *Service) bumpGroupCallRecordAttempts(callID string) {
	if s.db == nil {
		return
	}
	bg := mcontext.SetOperationID(context.Background(), "rtc-group-call-record-"+callID)
	if _, err := s.db.Pool.Exec(bg, `UPDATE rtc_group_calls SET msg_attempts = msg_attempts + 1 WHERE call_id = $1`, callID); err != nil {
		log.ZWarn(bg, "bump group call record attempts failed", err, "callID", callID)
	}
}

// sweepGroupCallRecords 补扫 msg_status=PENDING 的已终结群通话（进程内失败/重启/Kafka 闪断）。
func (s *Service) sweepGroupCallRecords(ctx context.Context) {
	if s.db == nil || s.records == nil {
		return
	}
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+groupCallColumns+`
		  FROM rtc_group_calls
		 WHERE msg_status = $1 AND state = $2
		 ORDER BY end_time ASC LIMIT $3`,
		msgStatusPending, GroupCallStateEnded, callRecordSweepLimit)
	if err != nil {
		log.ZWarn(ctx, "scan pending group call records failed", err)
		return
	}
	var pending []*GroupCall
	for rows.Next() {
		c, scanErr := scanGroupCall(rows)
		if scanErr != nil {
			rows.Close()
			log.ZWarn(ctx, "scan pending group call record failed", scanErr)
			return
		}
		pending = append(pending, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.ZWarn(ctx, "iterate pending group call records failed", err)
		return
	}
	for _, c := range pending {
		s.dispatchGroupCallRecord(ctx, c)
	}
	if len(pending) > 0 {
		log.ZInfo(ctx, "group call record sweep done", "pending", len(pending))
	}
}

// dispatchGroupCallRecordAsync 在终态事务提交后异步派发，失败由补扫兜底。
func (s *Service) dispatchGroupCallRecordAsync(ctx context.Context, callID string) {
	if s.records == nil || s.db == nil {
		return
	}
	go func() {
		s.recordMu.Lock()
		defer s.recordMu.Unlock()
		bg := mcontext.SetOperationID(context.Background(), "rtc-group-call-record-"+callID)
		call, err := s.GetGroupCall(bg, callID)
		if err != nil {
			log.ZWarn(ctx, "load group call for record message failed", err, "callID", callID)
			return
		}
		s.dispatchGroupCallRecord(bg, call)
	}()
}