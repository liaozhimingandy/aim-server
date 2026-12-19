package rtc

import (
	"context"
	"time"

	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// 通话记录消息状态（rtc_calls.msg_status / rtc_group_calls.msg_status）。
const (
	msgStatusNone      int16 = 0 // 未产生（通话未终结，或历史数据）
	msgStatusPending   int16 = 1 // 已终结，消息待生成
	msgStatusCreated   int16 = 2 // 消息已提交给 IM 消息服务
	msgStatusAbandoned int16 = 3 // 永久失败，不再重试（例如群已解散，群会话不再接收消息）
)

// callRecordSweepLimit 是单轮补扫的最大条数，避免一次扫描把长尾数据全量拉进内存。
const callRecordSweepLimit = 20

// dispatchCallRecord 把一条已终结的通话写入 IM 消息体系，并回写消息状态。
//
// 幂等由两层共同保证：
//   - ClientMsgID 由 call_id 派生（CallRecordID），消息服务侧走 (conversation_id, sender_id,
//     client_msg_id) 唯一约束 + 幂等记录，重复投递只会返回首次结果，不会二次分配 Seq；
//   - rtc_calls.msg_status 只允许从 PENDING 推进到 CREATED，重复派发不会重写业务字段。
//
// 因此即使"发送成功但进程在回写前崩溃"，下一轮补扫仍会用同一 ClientMsgID 重试，
// 由消息服务返回原始 serverMsgID，最终仍只有一条记录。
func (s *Service) dispatchCallRecord(ctx context.Context, call *Call) {
	if s.records == nil || s.db == nil {
		return
	}
	if call.RecordStatus() == "" {
		// 非终态或状态无法映射时不生成消息，避免写出语义不明的记录。
		return
	}
	msg, err := BuildCallRecordMessage(call)
	if err != nil {
		log.ZWarn(ctx, "build rtc call record message failed", err, "callID", call.CallID)
		return
	}
	// 派发使用独立上下文：HTTP 请求返回后仍要完成写入，不能被请求取消打断。
	// RPC 中间件强制要求 operationID，后台链路没有请求上下文，必须自带一个
	// 可追踪且稳定的 operationID（同一通话的重试沿用同一个，便于日志串联）。
	sendCtx := mcontext.SetOperationID(context.Background(), "rtc-call-record-"+call.CallID)
	sendCtx, cancel := context.WithTimeout(sendCtx, 15*time.Second)
	defer cancel()
	messageID, err := s.records.WriteCallRecord(sendCtx, msg)
	if err != nil {
		log.ZWarn(ctx, "write rtc call record message failed, will retry in sweep", err,
			"callID", call.CallID, "clientMsgID", msg.ClientMsgID, "contentType", msg.ContentType)
		s.bumpCallRecordAttempts(ctx, call.CallID)
		return
	}
	if _, err := s.db.Pool.Exec(sendCtx, `
		UPDATE rtc_calls
		   SET msg_status = $2, message_id = $3, message_time = $4, update_time = update_time
		 WHERE call_id = $1 AND msg_status = $5`,
		call.CallID, msgStatusCreated, messageID, msg.SendTime, msgStatusPending); err != nil {
		// 回写失败不影响已经落库的消息，下一轮补扫会重试并拿到同一条消息。
		log.ZWarn(ctx, "mark rtc call record message created failed", err,
			"callID", call.CallID, "messageID", messageID)
		return
	}
	log.ZInfo(ctx, "rtc call record message created", "callID", call.CallID,
		"messageID", messageID, "status", BuildCallRecord(call).Status, "contentType", msg.ContentType)
}

// bumpCallRecordAttempts 只做观测计数，不参与判定：消息生成不会因为次数上限被放弃。
func (s *Service) bumpCallRecordAttempts(ctx context.Context, callID string) {
	if s.db == nil {
		return
	}
	// 计数只用于观测，失败不应影响重试，因此使用不受请求生命周期影响的上下文。
	bg := mcontext.SetOperationID(context.Background(), "rtc-call-record-"+callID)
	if _, err := s.db.Pool.Exec(bg, `UPDATE rtc_calls SET msg_attempts = msg_attempts + 1 WHERE call_id = $1`, callID); err != nil {
		log.ZWarn(ctx, "bump rtc call record attempts failed", err, "callID", callID)
	}
}

// sweepCallRecords 扫描 msg_status=PENDING 的通话并补生成消息。
// 覆盖三类场景：进程内首次派发失败、Kafka/消息服务短暂不可用、服务重启。
func (s *Service) sweepCallRecords(ctx context.Context) {
	if s.db == nil || s.records == nil {
		return
	}
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+callColumns+`
		  FROM rtc_calls
		 WHERE msg_status = $1 AND state IN ($2,$3,$4,$5)
		 ORDER BY end_time ASC
		 LIMIT $6`,
		msgStatusPending, StateEnded, StateRejected, StateCancelled, StateFailed, callRecordSweepLimit)
	if err != nil {
		log.ZWarn(ctx, "scan pending rtc call records failed", err)
		return
	}
	var pending []*Call
	for rows.Next() {
		c, scanErr := scanCall(rows)
		if scanErr != nil {
			rows.Close()
			log.ZWarn(ctx, "scan pending rtc call record failed", scanErr)
			return
		}
		pending = append(pending, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.ZWarn(ctx, "iterate pending rtc call records failed", err)
		return
	}
	for _, c := range pending {
		s.dispatchCallRecord(ctx, c)
	}
	if len(pending) > 0 {
		log.ZInfo(ctx, "rtc call record sweep done", "pending", len(pending))
	}
}

// dispatchCallRecordAsync 在终态事务提交后异步派发，失败由补扫兜底。
func (s *Service) dispatchCallRecordAsync(ctx context.Context, callID string) {
	if s.records == nil || s.db == nil {
		return
	}
	go func() {
		s.recordMu.Lock()
		defer s.recordMu.Unlock()
		// 请求上下文在响应返回后会被取消，后台任务必须自己带一个不依赖请求的上下文。
		bg := mcontext.SetOperationID(context.Background(), "rtc-call-record-"+callID)
		call, err := s.GetCall(bg, callID)
		if err != nil {
			log.ZWarn(ctx, "load call for record message failed", err, "callID", callID)
			return
		}
		s.dispatchCallRecord(bg, call)
	}()
}
