package rtc

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/prommetrics"
	"github.com/aim-im/aim-tools/log"
)

// staleCallReason 是绝对兜底终结时写入 end_reason 的原因。
// 客户端只需要知道"这通电话已异常结束"，无需区分无人接听还是残留回收。
const staleCallReason = "stale"

// shouldCountRoomMissingByAge 判断"LiveKit 查不到 Room"能否直接计入缺失轮次。
//
// hasEvidence 表示是否观测到过该 Room 曾真实存在（room_started Webhook）。
// 通话刚创建、首个参与者还没连入 LiveKit 时 Room 尚未自动创建，属于正常现象，必须保守跳过；
// 但超过 grace 后仍然没有 Room，只可能是通话已经死了——此时即使 Webhook 从未上报
// （未配置、LiveKit 与 API 网络不通、事件丢失），也必须计入，否则活跃通话会永久卡在被跳过的分支。
func shouldCountRoomMissingByAge(hasEvidence bool, age, grace time.Duration) bool {
	if hasEvidence {
		return true
	}
	return grace <= 0 || age >= grace
}

// isStaleByLastActivity 判断通话是否已超过绝对兜底时长没有任何活动。
func isStaleByLastActivity(nowMS, lastActivityMS, staleMS int64) bool {
	if staleMS <= 0 || lastActivityMS <= 0 {
		return false
	}
	return nowMS-lastActivityMS >= staleMS
}

// sweepStaleActiveCalls 回收"活跃但早已没有任何活动"的单聊通话。
//
// 这是对账的最后一道兜底：不依赖 LiveKit 是否可查询、也不依赖 Webhook 证据，
// 只要最后活动时间（创建/接听/更新取最大值）超过 rtc.reconcile.staleCallSeconds（默认 3600s），
// 就地把 rtc_calls 置为 failed(stale)、回收 Room、补发通话记录消息。
// 缺这一步时，一旦"客户端异常断连 + Webhook 未上报"同时发生，rtc_calls 会永久停留在 connected(3)，
// 双方之后发起任何通话都会被判定 RTCCallBusy(1804)。
func (s *Service) sweepStaleActiveCalls(ctx context.Context) {
	if s.db == nil {
		return
	}
	staleMS := int64(s.cfg.Reconcile.EffectiveStaleCallSeconds()) * 1000
	if staleMS <= 0 {
		return
	}
	now := time.Now().UnixMilli()
	cutoff := now - staleMS
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_calls
		   SET state = $1, end_reason = $2, end_time = $3, update_time = $3,
		       msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
		 WHERE state IN ($5, $6, $7)
		   AND GREATEST(create_time, COALESCE(answered_time, 0), COALESCE(update_time, 0)) < $8
		 RETURNING call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device`,
		StateFailed, staleCallReason, now, msgStatusPending,
		StateInitiating, StateRinging, StateConnected, cutoff)
	if err != nil {
		log.ZWarn(ctx, "rtc stale single call sweep failed", err, "reconciliationStatus", "stale_sweep_failed")
		return
	}
	var stale []*Call
	for rows.Next() {
		c := &Call{State: StateFailed, EndReason: staleCallReason, EndTime: now, UpdateTime: now}
		if scanErr := rows.Scan(&c.CallID, &c.RoomName, &c.CallType, &c.CallerID, &c.CalleeID, &c.CallerDevice, &c.CalleeDevice); scanErr != nil {
			rows.Close()
			log.ZWarn(ctx, "rtc stale single call scan failed", scanErr)
			return
		}
		stale = append(stale, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.ZWarn(ctx, "rtc stale single call rows failed", err)
		return
	}
	for _, c := range stale {
		s.cleanupRoom(c.CallID, c.RoomName)
		s.emit(c, "call_failed", staleCallReason)
		s.dispatchCallRecordAsync(ctx, c.CallID)
		prommetrics.RTCReconcileInconsistencyInc("stale_call")
		s.upsertAnomaly(ctx, anomalyKey("stale_call", c.RoomName, c.CallID), "stale_call", c.CallID, callKindSingle, "",
			c.RoomName, "active single call exceeded staleCallSeconds without activity; finalized failed(stale)", true)
		log.ZWarn(ctx, "rtc stale single call reclaimed", nil, "callID", c.CallID, "roomName", c.RoomName,
			"reconciliationStatus", "stale_call_fixed", "errorCode", staleCallReason)
	}
}

// sweepStaleActiveGroups 回收"活跃但早已没有任何活动"的群通话，语义与 sweepStaleActiveCalls 一致。
func (s *Service) sweepStaleActiveGroups(ctx context.Context) {
	if s.db == nil {
		return
	}
	staleMS := int64(s.cfg.Reconcile.EffectiveStaleCallSeconds()) * 1000
	if staleMS <= 0 {
		return
	}
	now := time.Now().UnixMilli()
	cutoff := now - staleMS
	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+groupCallColumns+`
		  FROM rtc_group_calls
		 WHERE state = $1
		   AND GREATEST(created_time, COALESCE(started_time, 0), COALESCE(update_time, 0)) < $2
		 LIMIT 20`,
		GroupCallStateActive, cutoff)
	if err != nil {
		log.ZWarn(ctx, "rtc stale group call sweep failed", err, "reconciliationStatus", "stale_group_sweep_failed")
		return
	}
	var stale []*GroupCall
	for rows.Next() {
		c, scanErr := scanGroupCall(rows)
		if scanErr != nil {
			rows.Close()
			log.ZWarn(ctx, "rtc stale group call scan failed", scanErr)
			return
		}
		stale = append(stale, c)
	}
	rows.Close()
	for _, c := range stale {
		s.endGroupCallSystem(ctx, c, staleCallReason, msgStatusPending)
		prommetrics.RTCReconcileInconsistencyInc("stale_group_call")
		s.upsertAnomaly(ctx, anomalyKey("stale_group_call", c.RoomName, c.CallID), "stale_group_call", c.CallID, callKindGroup,
			c.GroupID, c.RoomName, "active group call exceeded staleCallSeconds without activity; finalized ended(stale)", true)
		log.ZWarn(ctx, "rtc stale group call reclaimed", nil, "callID", c.CallID, "groupID", c.GroupID,
			"roomName", c.RoomName, "reconciliationStatus", "stale_group_call_fixed", "errorCode", staleCallReason)
	}
}
