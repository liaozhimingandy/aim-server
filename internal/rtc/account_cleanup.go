package rtc

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RemoveUserFromActiveCalls 在管理员禁用/强制下线用户时清理其活跃 RTC 参与关系：
//   - 单人通话：将其仍在进行中的通话推进到终态并登记 LiveKit room 清理；
//   - 群通话：把用户从活跃群通话中置为 removed，移除其 LiveKit 参与者；
//     若群内已无名额占用者则结束整场群通话。
//
// 返回值用于审计 partial 判定：群成员 LiveKit 移除失败会返回错误并允许调用方重试；
// 重试时即使数据库已 removed，仍会按保存的 participant_identity 再次尝试移除。
func (s *Service) RemoveUserFromActiveCalls(ctx context.Context, userID, reason string) error {
	if s == nil || s.db == nil || userID == "" {
		return nil
	}
	if reason == "" {
		reason = "account_disabled"
	}
	var errsOut []error

	rows, err := s.db.Pool.Query(ctx, `
		SELECT call_id FROM rtc_call
		 WHERE (caller_id = $1 OR callee_id = $1)
		   AND state IN ($2, $3, $4)`,
		userID, StateInitiating, StateRinging, StateConnected)
	if err != nil {
		return fmt.Errorf("rtc: list active single calls: %w", err)
	}
	var callIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("rtc: scan active single call: %w", err)
		}
		callIDs = append(callIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("rtc: iterate active single calls: %w", err)
	}
	for _, callID := range callIDs {
		if _, err := s.EndCall(ctx, callID, userID, reason); err != nil &&
			!errors.Is(err, ErrCallTerminated) && !errors.Is(err, ErrCallNotFound) {
			errsOut = append(errsOut, fmt.Errorf("single call %s: %w", callID, err))
		}
	}

	// 活跃群通话中仍可能受邀/响铃/已接受/已加入/断线宽限的成员都需要被移出，避免禁用后仍可接听。
	grows, err := s.db.Pool.Query(ctx, `
		SELECT m.call_id
		  FROM rtc_group_call_member m
		  JOIN rtc_group_call c ON c.call_id = m.call_id
		 WHERE m.user_id = $1 AND c.state = $2
		   AND m.join_state IN ($3, $4, $5, $6, $7)`,
		userID, GroupCallStateActive, GroupMemberInvited, GroupMemberRinging,
		GroupMemberAccepted, GroupMemberJoined, GroupMemberDisconnected)
	if err != nil {
		return errors.Join(append(errsOut, fmt.Errorf("rtc: list active group calls: %w", err))...)
	}
	var groupCallIDs []string
	for grows.Next() {
		var id string
		if err := grows.Scan(&id); err != nil {
			grows.Close()
			return errors.Join(append(errsOut, fmt.Errorf("rtc: scan active group call: %w", err))...)
		}
		groupCallIDs = append(groupCallIDs, id)
	}
	grows.Close()
	if err := grows.Err(); err != nil {
		return errors.Join(append(errsOut, fmt.Errorf("rtc: iterate active group calls: %w", err))...)
	}
	for _, callID := range groupCallIDs {
		if err := s.removeGroupMemberForAccountControl(ctx, callID, userID, reason); err != nil {
			errsOut = append(errsOut, fmt.Errorf("group call %s: %w", callID, err))
		}
	}
	return errors.Join(errsOut...)
}

// removeGroupMemberForAccountControl 与 RemoveGroupCallMember 状态机一致，但由系统发起，
// 不要求操作者是群主/发起者；并同步移除 LiveKit 参与者以便调用方获知清理结果。
func (s *Service) removeGroupMemberForAccountControl(ctx context.Context, callID, userID, reason string) error {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return err
	}
	if !call.IsActive() {
		_ = tx.Commit(ctx)
		return nil
	}
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return err
	}
	if m == nil {
		_ = tx.Commit(ctx)
		return nil
	}
	alreadyRemoved := m.JoinState == GroupMemberRemoved
	now := time.Now().UnixMilli()
	ended := false
	if !alreadyRemoved {
		if _, err := tx.Exec(ctx, `
			UPDATE rtc_group_call_member
			   SET join_state = $1, left_at = $2, end_reason = $3, disconnect_deadline = 0, update_time = $2
			 WHERE call_id = $4 AND user_id = $5`,
			GroupMemberRemoved, now, reason, callID, userID); err != nil {
			return err
		}
		remaining, err := countOccupiedGroupMembersFrom(ctx, tx, callID, "")
		if err != nil {
			return err
		}
		if remaining == 0 {
			ended = true
			if _, err := tx.Exec(ctx, `
				UPDATE rtc_group_call
				   SET state = $1, end_time = $2, end_reason = $3, update_time = $2,
				       msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
				 WHERE call_id = $5 AND state = $6`,
				GroupCallStateEnded, now, reason, msgStatusPending, callID, GroupCallStateActive); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return err
	}
	if !alreadyRemoved {
		remaining := 0
		if ended {
			remaining = 0
		} else if n, cerr := countOccupiedGroupMembersFrom(ctx, s.db.Pool, callID, ""); cerr == nil {
			remaining = n
		}
		s.emitGroupEvent(ctx, latest, groupEvent{
			eventType: GroupEventParticipantRemoved, subjectUserID: userID, deviceID: m.DeviceID,
			state: GroupMemberRemoved, reason: reason, occupied: remaining,
		})
	}
	// 无论数据库是否已经 removed，都在重试路径再次尝试移除 LiveKit 参与者（幂等）。
	if m.ParticipantIdentity != "" {
		rmCtx, cancel := context.WithTimeout(ctx, roomCleanupTimeout)
		rmErr := s.RemoveParticipant(rmCtx, latest.RoomName, m.ParticipantIdentity)
		cancel()
		if rmErr != nil {
			return fmt.Errorf("remove livekit participant %s: %w", m.ParticipantIdentity, rmErr)
		}
	}
	if ended {
		s.emitGroupEvent(ctx, latest, groupEvent{eventType: GroupEventEnded, reason: reason, occupied: 0})
		s.cleanupGroupRoom(latest.CallID, latest.RoomName)
		s.dispatchGroupCallRecordAsync(ctx, latest.CallID)
	}
	return nil
}
