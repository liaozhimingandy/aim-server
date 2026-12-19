package rtc

import (
	"context"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/log"
)

// sweepGroupCalls 是群通话的周期自愈任务（复用现有 sweepLoop，5s 一次）：
//  1. 断线宽限期到期的 disconnected 成员 → left，释放名额；
//  2. 邀请/接受超时（超过 callTimeoutSeconds 未加入）→ timeout；
//  3. 群成员退出/被踢/群解散后，同步移出正在进行的群通话（复用群成员表，不另建群系统）；
//  4. 只剩发起者且邀请均已结束、长时间无人加入的群通话 → 超时结束（missed）。
func (s *Service) sweepGroupCalls(ctx context.Context, timeoutMS int64) {
	if s.db == nil {
		return
	}
	now := time.Now().UnixMilli()
	s.expireDisconnectedGroupMembers(ctx, now)
	s.expireGroupInvites(ctx, now, timeoutMS)
	s.reconcileGroupCallsWithGroup(ctx, now)
	s.sweepStaleGroupCalls(ctx, now, timeoutMS)
}

// expireDisconnectedGroupMembers 处理宽限期到期的异常断线成员：释放名额并通知。
func (s *Service) expireDisconnectedGroupMembers(ctx context.Context, now int64) {
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_group_call_members
		   SET join_state = $1, left_at = $2, end_reason = 'disconnect_timeout',
		       disconnect_deadline = 0, update_time = $2
		 WHERE join_state = $3 AND disconnect_deadline > 0 AND disconnect_deadline < $2
		 RETURNING call_id, group_id, user_id`,
		GroupMemberLeft, now, GroupMemberDisconnected)
	if err != nil {
		log.ZWarn(ctx, "expire disconnected group members failed", err)
		return
	}
	type expired struct{ callID, groupID, userID string }
	var list []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.callID, &e.groupID, &e.userID); err != nil {
			rows.Close()
			return
		}
		list = append(list, e)
	}
	rows.Close()
	for _, e := range list {
		call, err := s.GetGroupCall(ctx, e.callID)
		if err != nil {
			continue
		}
		occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, e.callID, "")
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventParticipantLeft, subjectUserID: e.userID,
			state: GroupMemberLeft, reason: "disconnect_timeout", occupied: occupied,
		})
		if call.IsActive() && occupied == 0 {
			s.endGroupCallSystem(ctx, call, "all_left", msgStatusPending)
		}
	}
}

// expireGroupInvites 把超过振铃超时仍未加入的 invited/ringing/accepted 成员置为 timeout。
// 注意：timeout 只结束「邀请」生命周期，不占名额；该群成员之后仍可按活跃通话重新 join。
func (s *Service) expireGroupInvites(ctx context.Context, now, timeoutMS int64) {
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_group_call_members
		   SET join_state = $1, left_at = $2, end_reason = 'invite_timeout', update_time = $2
		 WHERE join_state IN ($3, $4, $5) AND update_time < $6
		 RETURNING call_id, user_id`,
		GroupMemberTimeout, now, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted, now-timeoutMS)
	if err != nil {
		log.ZWarn(ctx, "expire group call invites failed", err)
		return
	}
	type expired struct{ callID, userID string }
	var list []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.callID, &e.userID); err != nil {
			rows.Close()
			return
		}
		list = append(list, e)
	}
	rows.Close()
	for _, e := range list {
		call, err := s.GetGroupCall(ctx, e.callID)
		if err != nil || !call.IsActive() {
			continue
		}
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventStateChanged, subjectUserID: e.userID,
			state: GroupMemberTimeout, reason: "invite_timeout", occupied: -1,
		})
	}
}

// reconcileGroupCallsWithGroup 复用 AIM 现有群成员表校验进行中的群通话：
//   - 群解散 → 结束整场群通话（end_reason=group_dismissed，消息标记永久失败，因群会话不再接收消息）；
//   - 成员被移出群/主动退群 → 从群通话移除（participant_removed），踢出 LiveKit 房间并释放名额。
func (s *Service) reconcileGroupCallsWithGroup(ctx context.Context, now int64) {
	rows, err := s.db.Pool.Query(ctx, `SELECT call_id, group_id FROM rtc_group_calls WHERE state = $1 LIMIT 100`, GroupCallStateActive)
	if err != nil {
		return
	}
	type activeCall struct{ callID, groupID string }
	var calls []activeCall
	for rows.Next() {
		var c activeCall
		if err := rows.Scan(&c.callID, &c.groupID); err != nil {
			rows.Close()
			return
		}
		calls = append(calls, c)
	}
	rows.Close()

	for _, ac := range calls {
		group, err := getGroupInfoFrom(ctx, s.db.Pool, ac.groupID)
		if err != nil || group.IsDismissed() {
			call, gerr := s.GetGroupCall(ctx, ac.callID)
			if gerr != nil || !call.IsActive() {
				continue
			}
			s.endGroupCallSystem(ctx, call, "group_dismissed", msgStatusAbandoned)
			continue
		}
		members, err := listGroupMembersFrom(ctx, s.db.Pool, ac.callID)
		if err != nil {
			continue
		}
		removedAny := false
		for _, m := range members {
			if !m.JoinState.OccupiesSlot() && m.JoinState != GroupMemberAccepted && m.JoinState != GroupMemberRinging && m.JoinState != GroupMemberInvited {
				continue
			}
			mi, err := getGroupMemberInfoFrom(ctx, s.db.Pool, ac.groupID, m.UserID)
			if err != nil {
				continue
			}
			if mi != nil {
				continue // 仍是群成员
			}
			if m.JoinState.OccupiesSlot() {
				if _, err := s.db.Pool.Exec(ctx, `
					UPDATE rtc_group_call_members
					   SET join_state = $1, left_at = $2, end_reason = 'kicked_from_group',
					       disconnect_deadline = 0, update_time = $2
					 WHERE call_id = $3 AND user_id = $4 AND join_state IN ($5, $6)`,
					GroupMemberRemoved, now, ac.callID, m.UserID, GroupMemberJoined, GroupMemberDisconnected); err != nil {
					continue
				}
				removedAny = true
				call, gerr := s.GetGroupCall(ctx, ac.callID)
				if gerr != nil {
					continue
				}
				occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, ac.callID, "")
				s.emitGroupEvent(ctx, call, groupEvent{
					eventType: GroupEventParticipantRemoved, subjectUserID: m.UserID, deviceID: m.DeviceID,
					state: GroupMemberRemoved, reason: "kicked_from_group", occupied: occupied,
				})
				s.removeParticipantAsync(call.RoomName, m.ParticipantIdentity)
			} else {
				// 仅被邀请/已接受但未加入：直接结束邀请
				_, _ = s.db.Pool.Exec(ctx, `
					UPDATE rtc_group_call_members
					   SET join_state = $1, left_at = $2, end_reason = 'kicked_from_group', update_time = $2
					 WHERE call_id = $3 AND user_id = $4 AND join_state IN ($5, $6, $7)`,
					GroupMemberRemoved, now, ac.callID, m.UserID, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted)
			}
		}
		if removedAny {
			call, gerr := s.GetGroupCall(ctx, ac.callID)
			if gerr == nil && call.IsActive() {
				if occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, ac.callID, ""); occupied == 0 {
					s.endGroupCallSystem(ctx, call, "all_left", msgStatusPending)
				}
			}
		}
	}
}

// sweepStaleGroupCalls 处理「发起后长时间无人加入」的群通话：只剩发起者、没有仍在
// 邀请/已接受未加入的成员，且已超过 callTimeoutSeconds → 结束时映射为 missed。
func (s *Service) sweepStaleGroupCalls(ctx context.Context, now, timeoutMS int64) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+groupCallColumns+`
		  FROM rtc_group_calls c
		 WHERE c.state = $1 AND c.started_time = 0 AND c.created_time < $2
		   AND NOT EXISTS (
		     SELECT 1 FROM rtc_group_call_members m
		      WHERE m.call_id = c.call_id AND m.join_state IN ($3,$4,$5))
		 LIMIT 20`,
		GroupCallStateActive, now-timeoutMS, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted)
	if err != nil {
		return
	}
	var stale []*GroupCall
	for rows.Next() {
		c, err := scanGroupCall(rows)
		if err != nil {
			rows.Close()
			return
		}
		stale = append(stale, c)
	}
	rows.Close()
	for _, c := range stale {
		// 只有发起者一人占名额时才按超时结束；有其他成员已加入则说明 started_time 已应更新。
		occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, c.CallID, "")
		if occupied > 1 {
			continue
		}
		s.endGroupCallSystem(ctx, c, "timeout", msgStatusPending)
	}
}

// endGroupCallSystem 由服务端内部（扫描任务）结束整场群通话，无操作人权限校验。
func (s *Service) endGroupCallSystem(ctx context.Context, call *GroupCall, reason string, msgStatus int16) {
	now := time.Now().UnixMilli()
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		log.ZWarn(ctx, "end group call system begin tx failed", err, "callID", call.CallID)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	res, err := tx.Exec(ctx, `UPDATE rtc_group_calls
		SET state = $1, end_time = $2, end_reason = $3, update_time = $2,
		    msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
		WHERE call_id = $5 AND state = $6`,
		GroupCallStateEnded, now, reason, msgStatus, call.CallID, GroupCallStateActive)
	if err != nil || res.RowsAffected() == 0 {
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = 'call_ended', disconnect_deadline = 0, update_time = $2
		WHERE call_id = $3 AND join_state IN ($4, $5)`,
		GroupMemberLeft, now, call.CallID, GroupMemberJoined, GroupMemberDisconnected); err != nil {
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = 'call_ended', update_time = $2
		WHERE call_id = $3 AND join_state IN ($4, $5, $6)`,
		GroupMemberTimeout, now, call.CallID, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted); err != nil {
		return
	}
	if err := tx.Commit(ctx); err != nil {
		return
	}
	latest, err := s.GetGroupCall(ctx, call.CallID)
	if err != nil {
		return
	}
	s.emitGroupEvent(ctx, latest, groupEvent{eventType: GroupEventEnded, reason: reason, occupied: 0})
	s.cleanupGroupRoom(latest.CallID, latest.RoomName)
	if msgStatus == msgStatusPending {
		s.dispatchGroupCallRecordAsync(ctx, latest.CallID)
	}
}

// cleanupGroupRoom 在群通话终态后登记待清理 Room（rtc_room_cleanup）并异步尝试删除；
// 删除成功后写 rtc_group_calls.room_cleaned=true，失败由 sweepGroupRoomCleanup 指数退避重试。
// 第五阶段起与单人通话共用统一清理队列（含重试上限、人工标记与异常队列）。
func (s *Service) cleanupGroupRoom(callID, room string) {
	s.enqueueAndProcessRoomCleanup(callID, callKindGroup, room)
}

func isLiveKitNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not_found") || strings.Contains(msg, "404") || strings.Contains(msg, "does not exist")
}

// sweepGroupRoomCleanup 复用统一清理队列：先回填群通话终态但 room_cleaned=false 的记录，
// 再按持久化队列重试删除（服务重启 / 删除请求失败的恢复）。
func (s *Service) sweepGroupRoomCleanup(ctx context.Context) {
	s.sweepRoomCleanup(ctx)
}