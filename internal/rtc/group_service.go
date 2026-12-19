package rtc

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/log"
	"github.com/jackc/pgx/v5"
)

const groupCallColumns = `call_id, group_id, room_name, call_type, initiator_id, initiator_device, state,
	max_participants, created_time, started_time, end_time, end_reason, room_cleaned,
	msg_status, msg_attempts, message_id, message_time, update_time`

const groupMemberColumns = `call_id, group_id, user_id, device_id, participant_identity, join_state,
	invited_by, joined_at, left_at, disconnect_deadline, end_reason, update_time`

func scanGroupCall(row pgx.Row) (*GroupCall, error) {
	var c GroupCall
	err := row.Scan(&c.CallID, &c.GroupID, &c.RoomName, &c.CallType, &c.InitiatorID, &c.InitiatorDevice, &c.State,
		&c.MaxParticipants, &c.CreatedTime, &c.StartedTime, &c.EndTime, &c.EndReason, &c.RoomCleaned,
		&c.MsgStatus, &c.MsgAttempts, &c.MessageID, &c.MessageTime, &c.UpdateTime)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGroupCallNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func getGroupCallFrom(ctx context.Context, q rowQuerier, callID string) (*GroupCall, error) {
	return scanGroupCall(q.QueryRow(ctx, `SELECT `+groupCallColumns+` FROM rtc_group_calls WHERE call_id = $1`, callID))
}

// lockGroupCallFrom 在事务内对群通话主记录加行锁（SELECT ... FOR UPDATE），
// 是「人数校验 + 成员占位」原子化的串行化点：所有实例的 join/leave/end/remove
// 都先拿这一行的锁，跨进程有效。
func lockGroupCallFrom(ctx context.Context, q rowQuerier, callID string) (*GroupCall, error) {
	return scanGroupCall(q.QueryRow(ctx, `SELECT `+groupCallColumns+` FROM rtc_group_calls WHERE call_id = $1 FOR UPDATE`, callID))
}

func scanGroupMember(row pgx.Row) (*GroupMember, error) {
	var m GroupMember
	err := row.Scan(&m.CallID, &m.GroupID, &m.UserID, &m.DeviceID, &m.ParticipantIdentity, &m.JoinState,
		&m.InvitedBy, &m.JoinedAt, &m.LeftAt, &m.DisconnectDeadline, &m.EndReason, &m.UpdateTime)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// getGroupMemberFrom 返回成员行；不存在时返回 (nil, nil)。
func getGroupMemberFrom(ctx context.Context, q rowQuerier, callID, userID string) (*GroupMember, error) {
	m, err := scanGroupMember(q.QueryRow(ctx, `SELECT `+groupMemberColumns+`
		FROM rtc_group_call_members WHERE call_id = $1 AND user_id = $2`, callID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func listGroupMembersFrom(ctx context.Context, q rowsQuerier, callID string) ([]*GroupMember, error) {
	rows, err := q.Query(ctx, `SELECT `+groupMemberColumns+`
		FROM rtc_group_call_members WHERE call_id = $1 ORDER BY joined_at ASC, user_id ASC`, callID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*GroupMember
	for rows.Next() {
		m, err := scanGroupMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// countOccupiedGroupMembersFrom 统计一场群通话当前占用名额的用户数。
// 口径唯一：join_state IN (joined=4, disconnected=9)。excludeUserID 非空时不计该用户。
func countOccupiedGroupMembersFrom(ctx context.Context, q rowQuerier, callID, excludeUserID string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `
		SELECT count(1) FROM rtc_group_call_members
		 WHERE call_id = $1 AND join_state IN ($2, $3) AND ($4 = '' OR user_id <> $4)`,
		callID, GroupMemberJoined, GroupMemberDisconnected, excludeUserID).Scan(&n)
	return n, err
}

// userInActiveCallFrom 判断用户是否已经占用了某场进行中的通话（单人 1:1 或群通话）。
// 被邀请/接受但未加入不占名额，不算 busy。
func userInActiveCallFrom(ctx context.Context, q rowQuerier, userID string) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `
		SELECT count(1) FROM rtc_calls
		 WHERE state IN ($1, $2, $3) AND (caller_id = $4 OR callee_id = $4)`,
		StateInitiating, StateRinging, StateConnected, userID).Scan(&n)
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	err = q.QueryRow(ctx, `
		SELECT count(1) FROM rtc_group_call_members m
		  JOIN rtc_group_calls c ON c.call_id = m.call_id
		 WHERE m.user_id = $1 AND c.state = $2 AND m.join_state IN ($3, $4)`,
		userID, GroupCallStateActive, GroupMemberJoined, GroupMemberDisconnected).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// memberMuted 复用 AIM 群聊体系的禁言语义（与 internal/rpc/msg/verify.go 一致）：
// 群主不受限制；普通成员被禁言（mute_end_time > now）或全群禁言时不可发言（发起/邀请通话）。
// 群管理员在全群禁言时不受限，但仍受个人禁言约束。
func memberMuted(group *GroupInfo, m *GroupMemberInfo) bool {
	if m == nil {
		return true
	}
	if m.RoleLevel == groupRoleOwner {
		return false
	}
	if m.Muted {
		return true
	}
	if group != nil && group.Status == groupStatusMuted && m.RoleLevel != groupRoleAdmin {
		return true
	}
	return false
}

// checkGroupPermission 校验用户是该群成员，且群未解散。返回群信息与成员信息。
func checkGroupMemberFrom(ctx context.Context, q rowQuerier, groupID, userID string) (*GroupInfo, *GroupMemberInfo, error) {
	group, err := getGroupInfoFrom(ctx, q, groupID)
	if err != nil {
		if errors.Is(err, errGroupNotFound) {
			return nil, nil, ErrNotGroupMember
		}
		return nil, nil, err
	}
	if group.IsDismissed() {
		return nil, nil, ErrNotGroupMember
	}
	m, err := getGroupMemberInfoFrom(ctx, q, groupID, userID)
	if err != nil {
		return nil, nil, err
	}
	if m == nil {
		return nil, nil, ErrNotGroupMember
	}
	return group, m, nil
}

// normalizeInvitees 去重、剔除发起者/操作者自身，并用群成员表校验每个被邀请者都是群成员。
// 任何非群成员都直接拒绝整个邀请请求（避免部分成功造成状态模糊）。
func normalizeInviteesFrom(ctx context.Context, q rowQuerier, groupID, excludeUserID string, userIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, uid := range userIDs {
		if uid == "" || uid == excludeUserID || seen[uid] {
			continue
		}
		seen[uid] = true
		out = append(out, uid)
	}
	if len(out) == 0 {
		return nil, nil
	}
	for _, uid := range out {
		mi, err := getGroupMemberInfoFrom(ctx, q, groupID, uid)
		if err != nil {
			return nil, err
		}
		if mi == nil {
			return nil, ErrNotGroupMember
		}
	}
	return out, nil
}

// groupRoomName 生成群通话的 LiveKit room 名。客户端不能传入或覆盖。
// 使用独立 "-g-" 段，便于孤儿房间清理时与单人 room 区分。
func (s *Service) groupRoomName(callID string) string {
	prefix := s.cfg.RoomPrefix
	if prefix == "" {
		prefix = "aim"
	}
	return prefix + "-g-" + callID
}

// StartGroupCall 在现有群聊中发起一场群语音/视频通话。
//   - 只有群成员可以发起；被禁言成员（且非群主/管理员）被拒绝（复用群禁言规则）；
//   - 同一群同一时刻只允许一场活跃群通话（advisory lock + 唯一索引，跨实例）；
//   - 发起者自动加入并占用第 1 个名额；
//   - inviteUserIDs 可选：被邀请成员进入 invited 状态（不占名额），后续可 accept/reject/join；
//   - call_id / room_name / participant identity / token 全部由服务端生成。
func (s *Service) StartGroupCall(ctx context.Context, initiatorID, groupID string, callType int16, deviceID string, inviteUserIDs []string) (*GroupCall, *JoinToken, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if initiatorID == "" || groupID == "" || deviceID == "" {
		return nil, nil, ErrInvalidArgs
	}
	if callType != CallTypeAudio && callType != CallTypeVideo {
		return nil, nil, ErrInvalidArgs
	}
	if err := s.checkLiveKitReady(); err != nil {
		return nil, nil, err
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, "rtc:groupcall:"+groupID); err != nil {
		return nil, nil, err
	}
	group, memberInfo, err := checkGroupMemberFrom(ctx, tx, groupID, initiatorID)
	if err != nil {
		return nil, nil, err
	}
	if memberMuted(group, memberInfo) {
		return nil, nil, ErrGroupCallForbidden
	}

	// 同一个群只允许一场进行中的群通话。
	var activeID string
	err = tx.QueryRow(ctx, `SELECT call_id FROM rtc_group_calls WHERE group_id = $1 AND state = $2 LIMIT 1`,
		groupID, GroupCallStateActive).Scan(&activeID)
	if err == nil {
		return nil, nil, ErrGroupCallActive
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}

	// 发起者不能已在其他进行中的通话（单人/群通话）里占名额。
	if busy, err := userInActiveCallFrom(ctx, tx, initiatorID); err != nil {
		return nil, nil, err
	} else if busy {
		return nil, nil, ErrCallBusy
	}

	invitees, err := normalizeInviteesFrom(ctx, tx, groupID, initiatorID, inviteUserIDs)
	if err != nil {
		return nil, nil, err
	}

	callID, err := newCallID()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UnixMilli()
	call := &GroupCall{
		CallID:          callID,
		GroupID:         groupID,
		RoomName:        s.groupRoomName(callID),
		CallType:        callType,
		InitiatorID:     initiatorID,
		InitiatorDevice: deviceID,
		State:           GroupCallStateActive,
		MaxParticipants: s.cfg.MaxParticipants(callType),
		CreatedTime:     now,
		UpdateTime:      now,
		MsgStatus:       msgStatusNone,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO rtc_group_calls (call_id, group_id, room_name, call_type, initiator_id, initiator_device,
		                             state, max_participants, created_time, update_time)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9)`,
		call.CallID, call.GroupID, call.RoomName, call.CallType, call.InitiatorID, call.InitiatorDevice,
		call.State, call.MaxParticipants, call.CreatedTime); err != nil {
		return nil, nil, err
	}
	// 发起者直接进入 joined，计入第 1 个名额。
	if _, err := tx.Exec(ctx, `
		INSERT INTO rtc_group_call_members (call_id, group_id, user_id, device_id, participant_identity,
		                                    join_state, invited_by, joined_at, update_time)
		VALUES ($1,$2,$3,$4,$5,$6,'self',$7,$7)`,
		call.CallID, call.GroupID, initiatorID, deviceID,
		groupParticipantIdentity(call.CallID, initiatorID, deviceID), GroupMemberJoined, now); err != nil {
		return nil, nil, err
	}
	for _, uid := range invitees {
		if _, err := tx.Exec(ctx, `
			INSERT INTO rtc_group_call_members (call_id, group_id, user_id, join_state, invited_by, update_time)
			VALUES ($1,$2,$3,$4,$5,$6)`,
			call.CallID, call.GroupID, uid, GroupMemberInvited, initiatorID, now); err != nil {
			return nil, nil, err
		}
	}
	// 与单人 AcceptCall 一致：token 在提交前签出，签名失败直接回滚，不留中间态。
	join, err := s.buildGroupJoinToken(call, initiatorID, deviceID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}

	// 事件（复用 IM WebSocket，尽力而为，不影响状态机结果）。
	all := s.groupMemberIDs(ctx, groupID)
	var others []string
	for _, uid := range all {
		if uid != initiatorID {
			others = append(others, uid)
		}
	}
	if len(others) > 0 {
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventIncoming, subjectUserID: initiatorID, deviceID: deviceID,
			state: GroupMemberJoined, occupied: 1, recipients: others,
		})
	}
	for _, uid := range invitees {
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventInvited, subjectUserID: uid,
			state: GroupMemberInvited, occupied: 1,
			recipients: []string{uid},
		})
	}
	s.emitGroupEvent(ctx, call, groupEvent{
		eventType: GroupEventParticipantJoined, subjectUserID: initiatorID, deviceID: deviceID,
		state: GroupMemberJoined, occupied: 1, recipients: all,
	})
	if len(invitees) > 0 {
		// invited → ringing：邀请事件已推送，等待成员响应。
		if _, err := s.db.Pool.Exec(ctx, `UPDATE rtc_group_call_members SET join_state = $1, update_time = $2
			WHERE call_id = $3 AND join_state = $4`, GroupMemberRinging, now, call.CallID, GroupMemberInvited); err != nil {
			log.ZWarn(ctx, "mark group call invitees ringing failed", err, "callID", call.CallID)
		}
	}
	return call, join, nil
}

// InviteGroupMembers 在已活跃的群通话中邀请指定群成员。
// 只有群成员可以邀请；被邀请者必须也是群成员。重复邀请幂等。
func (s *Service) InviteGroupMembers(ctx context.Context, callID, operatorID string, userIDs []string) ([]*GroupMember, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callID == "" || operatorID == "" || len(userIDs) == 0 {
		return nil, ErrInvalidArgs
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, err
	}
	if !call.IsActive() {
		return nil, ErrCallTerminated
	}
	group, operator, err := checkGroupMemberFrom(ctx, tx, call.GroupID, operatorID)
	if err != nil {
		return nil, err
	}
	if memberMuted(group, operator) {
		return nil, ErrGroupCallForbidden
	}
	invitees, err := normalizeInviteesFrom(ctx, tx, call.GroupID, operatorID, userIDs)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	var newlyInvited []string
	for _, uid := range invitees {
		// 仅对未加入/未邀请过的成员生效；joined/joined 态重复邀请不改变状态。
		var out string
		err := tx.QueryRow(ctx, `
			INSERT INTO rtc_group_call_members (call_id, group_id, user_id, join_state, invited_by, update_time)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (call_id, user_id) DO UPDATE
			   SET join_state = $4, invited_by = $5, end_reason = '', update_time = $6
			 WHERE rtc_group_call_members.join_state IN ($7,$8,$9,$10)
			RETURNING user_id`,
			call.CallID, call.GroupID, uid, GroupMemberInvited, operatorID, now,
			GroupMemberLeft, GroupMemberRejected, GroupMemberTimeout, GroupMemberRemoved).Scan(&out)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // 已 joined / accepted / 已邀请，幂等
		}
		if err != nil {
			return nil, err
		}
		newlyInvited = append(newlyInvited, uid)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, call.CallID, "")
	for _, uid := range newlyInvited {
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventInvited, subjectUserID: uid, state: GroupMemberInvited,
			occupied: occupied, recipients: []string{uid},
		})
	}
	if len(newlyInvited) > 0 {
		if _, err := s.db.Pool.Exec(ctx, `UPDATE rtc_group_call_members SET join_state = $1, update_time = $2
			WHERE call_id = $3 AND join_state = $4`, GroupMemberRinging, now, call.CallID, GroupMemberInvited); err != nil {
			log.ZWarn(ctx, "mark group call invitees ringing failed", err, "callID", call.CallID)
		}
	}
	return s.GetGroupCallParticipants(ctx, call.CallID, operatorID)
}

// AcceptGroupCall 成员接受群通话邀请。accepted 态不占名额、不签发 token；
// 真正占位与签发凭证在 JoinGroupCall 中原子完成。同一设备重复接受幂等。
func (s *Service) AcceptGroupCall(ctx context.Context, callID, userID, deviceID string) (*GroupCall, *GroupMember, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" || deviceID == "" {
		return nil, nil, ErrInvalidArgs
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, nil, err
	}
	if !call.IsActive() {
		return nil, nil, ErrCallTerminated
	}
	if _, _, err := checkGroupMemberFrom(ctx, tx, call.GroupID, userID); err != nil {
		return nil, nil, err
	}
	now := time.Now().UnixMilli()
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	changed := false
	switch {
	case m == nil:
		if _, err := tx.Exec(ctx, `
			INSERT INTO rtc_group_call_members (call_id, group_id, user_id, device_id, join_state, invited_by, update_time)
			VALUES ($1,$2,$3,$4,$5,'self',$6)`,
			call.CallID, call.GroupID, userID, deviceID, GroupMemberAccepted, now); err != nil {
			return nil, nil, err
		}
		changed = true
	case m.JoinState == GroupMemberAccepted:
		if m.DeviceID != deviceID {
			if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members SET device_id = $1, update_time = $2
				WHERE call_id = $3 AND user_id = $4`, deviceID, now, callID, userID); err != nil {
				return nil, nil, err
			}
		}
	case m.JoinState == GroupMemberInvited || m.JoinState == GroupMemberRinging ||
		m.JoinState == GroupMemberLeft || m.JoinState == GroupMemberTimeout:
		if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
			SET join_state = $1, device_id = $2, left_at = 0, end_reason = '', update_time = $3
			WHERE call_id = $4 AND user_id = $5`,
			GroupMemberAccepted, deviceID, now, callID, userID); err != nil {
			return nil, nil, err
		}
		changed = true
	case m.JoinState == GroupMemberJoined || m.JoinState == GroupMemberDisconnected:
		// 已在通话中：只有活动设备可以重复 accept，其它设备不能凭 userID 操作。
		if m.DeviceID != deviceID {
			return nil, nil, ErrDeviceUnauthorized
		}
	default: // rejected / removed
		return nil, nil, ErrStateConflict
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, nil, err
	}
	member, err := getGroupMemberFrom(ctx, s.db.Pool, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	if changed {
		s.emitGroupEvent(ctx, latest, groupEvent{
			eventType: GroupEventAccepted, subjectUserID: userID, deviceID: deviceID,
			state: GroupMemberAccepted, occupied: -1, reason: "accepted",
		})
	}
	return latest, member, nil
}

// RejectGroupCall 成员拒绝群通话邀请（不占名额）。重复拒绝幂等。
func (s *Service) RejectGroupCall(ctx context.Context, callID, userID, deviceID, reason string) (*GroupCall, *GroupMember, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" {
		return nil, nil, ErrInvalidArgs
	}
	if reason == "" {
		reason = "rejected"
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := checkGroupMemberFrom(ctx, tx, call.GroupID, userID); err != nil {
		return nil, nil, err
	}
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	if m != nil && m.JoinState == GroupMemberRejected {
		// 幂等
		if err := tx.Commit(ctx); err != nil {
			return nil, nil, err
		}
		latest, _ := s.GetGroupCall(ctx, callID)
		return latest, m, nil
	}
	if !call.IsActive() {
		return nil, nil, ErrCallTerminated
	}
	if m == nil {
		return nil, nil, ErrStateConflict
	}
	switch m.JoinState {
	case GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted:
	default:
		// joined/disconnected 需要走 leave；left/timeout/removed 无需再拒绝
		return nil, nil, ErrStateConflict
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = $3, device_id = CASE WHEN device_id = '' THEN $4 ELSE device_id END,
		    disconnect_deadline = 0, update_time = $2
		WHERE call_id = $5 AND user_id = $6`,
		GroupMemberRejected, now, reason, deviceID, callID, userID); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, nil, err
	}
	member, err := getGroupMemberFrom(ctx, s.db.Pool, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	s.emitGroupEvent(ctx, latest, groupEvent{
		eventType: GroupEventRejected, subjectUserID: userID, deviceID: deviceID,
		state: GroupMemberRejected, reason: reason, occupied: -1,
	})
	return latest, member, nil
}

// JoinGroupCall 加入群通话的媒体房间（原子占名额 + 签发 token）。
//
// 这是「9 人并发控制」的唯一入口，原子性由 PostgreSQL 事务 + 主记录行锁保证：
//  1. SELECT ... FOR UPDATE 锁住 rtc_group_calls 的该场通话行（跨实例串行化）；
//  2. 同一用户已有 joined/disconnected 行 → 幂等或原子设备切换（不重复占名额）；
//  3. 其他情况先统计占名额人数（joined + disconnected），>= max_participants 直接
//     返回 ErrGroupCallFull，第 10 个不同用户不可能写入 joined；
//  4. 只有通过校验才写入 joined 并提交；签名失败回滚（保持未占位）。
func (s *Service) JoinGroupCall(ctx context.Context, callID, userID, deviceID string) (*GroupCall, *JoinToken, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" || deviceID == "" {
		return nil, nil, ErrInvalidArgs
	}
	if err := s.checkLiveKitReady(); err != nil {
		return nil, nil, err
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, nil, err
	}
	if !call.IsActive() {
		return nil, nil, ErrCallTerminated
	}
	groupInfo, groupMember, err := checkGroupMemberFrom(ctx, tx, call.GroupID, userID)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UnixMilli()
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	// 复用 AIM 群禁言语义：被禁言（或全群禁言下的普通成员）不可加入并发布媒体；
	// 已在通话中（占名额）的成员不受影响，避免中途被禁言导致断线后无法重连。
	if !(m != nil && m.JoinState.OccupiesSlot()) && memberMuted(groupInfo, groupMember) {
		return nil, nil, ErrGroupCallForbidden
	}
	// 被发起者/管理员移出通话的成员需重新被邀请（invite 会把 removed 重置为 ringing）后才能加入。
	if m != nil && m.JoinState == GroupMemberRemoved {
		return nil, nil, ErrGroupCallForbidden
	}

	var oldIdentity string // 设备切换时要踢掉的旧 identity
	switch {
	case m != nil && m.JoinState.OccupiesSlot():
		if m.DeviceID == deviceID {
			// 幂等重复加入：同一设备返回同一 identity 的新 token，不重复占名额。
			if m.JoinState == GroupMemberDisconnected {
				if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
					SET join_state = $1, disconnect_deadline = 0, update_time = $2
					WHERE call_id = $3 AND user_id = $4`, GroupMemberJoined, now, callID, userID); err != nil {
					return nil, nil, err
				}
			}
		} else {
			// 同一用户的另一台设备：服务端原子替换活动设备，名额仍只占 1 个。
			oldIdentity = m.ParticipantIdentity
			if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
				SET device_id = $1, participant_identity = $2, join_state = $3, disconnect_deadline = 0, update_time = $4
				WHERE call_id = $5 AND user_id = $6`,
				deviceID, groupParticipantIdentity(call.CallID, userID, deviceID), GroupMemberJoined, now, callID, userID); err != nil {
				return nil, nil, err
			}
		}
	default:
		// 新占名额（或从 invited/accepted/left/rejected/timeout/removed 重新加入）：
		// 必须在锁内统计并校验上限。
		occupied, err := countOccupiedGroupMembersFrom(ctx, tx, call.CallID, userID)
		if err != nil {
			return nil, nil, err
		}
		if occupied >= call.MaxParticipants {
			return nil, nil, ErrGroupCallFull
		}
		// 同一用户不能同时在另一场进行中的通话里占名额。
		var other int
		if err := tx.QueryRow(ctx, `
			SELECT count(1) FROM rtc_group_call_members m
			  JOIN rtc_group_calls c ON c.call_id = m.call_id
			 WHERE m.user_id = $1 AND m.call_id <> $2 AND c.state = $3 AND m.join_state IN ($4, $5)`,
			userID, call.CallID, GroupCallStateActive, GroupMemberJoined, GroupMemberDisconnected).Scan(&other); err != nil {
			return nil, nil, err
		}
		if other > 0 {
			return nil, nil, ErrCallBusy
		}
		var single int
		if err := tx.QueryRow(ctx, `
			SELECT count(1) FROM rtc_calls WHERE state IN ($1,$2,$3) AND (caller_id = $4 OR callee_id = $4)`,
			StateInitiating, StateRinging, StateConnected, userID).Scan(&single); err != nil {
			return nil, nil, err
		}
		if single > 0 {
			return nil, nil, ErrCallBusy
		}
		identity := groupParticipantIdentity(call.CallID, userID, deviceID)
		if m == nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO rtc_group_call_members (call_id, group_id, user_id, device_id, participant_identity,
				                                    join_state, invited_by, joined_at, update_time)
				VALUES ($1,$2,$3,$4,$5,$6,'self',$7,$7)`,
				call.CallID, call.GroupID, userID, deviceID, identity, GroupMemberJoined, now); err != nil {
				return nil, nil, err
			}
		} else {
			if _, err := tx.Exec(ctx, `
				UPDATE rtc_group_call_members
				   SET device_id = $1, participant_identity = $2, join_state = $3,
				       joined_at = CASE WHEN joined_at = 0 THEN $4 ELSE joined_at END,
				       left_at = 0, end_reason = '', disconnect_deadline = 0, update_time = $4
				 WHERE call_id = $5 AND user_id = $6`,
				deviceID, identity, GroupMemberJoined, now, call.CallID, userID); err != nil {
				return nil, nil, err
			}
		}
		if call.StartedTime == 0 && userID != call.InitiatorID {
			if _, err := tx.Exec(ctx, `UPDATE rtc_group_calls SET started_time = $1, update_time = $1
				WHERE call_id = $2 AND started_time = 0`, now, call.CallID); err != nil {
				return nil, nil, err
			}
			call.StartedTime = now
		}
	}

	join, err := s.buildGroupJoinToken(call, userID, deviceID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}

	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, nil, err
	}
	occupied, _ := countOccupiedGroupMembersFrom(ctx, s.db.Pool, callID, "")
	s.emitGroupEvent(ctx, latest, groupEvent{
		eventType: GroupEventParticipantJoined, subjectUserID: userID, deviceID: deviceID,
		state: GroupMemberJoined, occupied: occupied,
	})
	if oldIdentity != "" && oldIdentity != join.Identity {
		// 设备切换：把旧设备踢出 LiveKit 房间，旧 token 的 identity 与新设备不同。
		s.removeParticipantAsync(latest.RoomName, oldIdentity)
	}
	return latest, join, nil
}

// LeaveGroupCall 成员主动离开群通话并释放名额。
// 只有该用户当前绑定的活动设备可以离开（其它设备不能替用户释放名额）。
// 所有成员都离开后按策略结束整场通话（end_reason=all_left）；单个成员离开不会结束通话。
func (s *Service) LeaveGroupCall(ctx context.Context, callID, userID, deviceID, reason string) (*GroupCall, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" || deviceID == "" {
		return nil, ErrInvalidArgs
	}
	if reason == "" {
		reason = "left"
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, err
	}
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	// 幂等：已经离开/被移除/拒绝的成员重复 leave 直接返回当前通话。
	if m != nil && (m.JoinState == GroupMemberLeft || m.JoinState == GroupMemberRemoved || m.JoinState == GroupMemberRejected) {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return s.GetGroupCall(ctx, callID)
	}
	if !call.IsActive() {
		return nil, ErrCallTerminated
	}
	if m == nil || !m.JoinState.OccupiesSlot() {
		return nil, ErrStateConflict
	}
	if m.DeviceID != deviceID {
		return nil, ErrDeviceUnauthorized
	}
	identity := m.ParticipantIdentity
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = $3, disconnect_deadline = 0, update_time = $2
		WHERE call_id = $4 AND user_id = $5`, GroupMemberLeft, now, reason, callID, userID); err != nil {
		return nil, err
	}
	remaining, err := countOccupiedGroupMembersFrom(ctx, tx, callID, "")
	if err != nil {
		return nil, err
	}
	ended := false
	if remaining == 0 {
		ended = true
		if _, err := tx.Exec(ctx, `UPDATE rtc_group_calls
			SET state = $1, end_time = $2, end_reason = 'all_left', update_time = $2,
			    msg_status = CASE WHEN msg_status = 0 THEN $3 ELSE msg_status END
			WHERE call_id = $4 AND state = $5`,
			GroupCallStateEnded, now, msgStatusPending, callID, GroupCallStateActive); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	s.emitGroupEvent(ctx, latest, groupEvent{
		eventType: GroupEventParticipantLeft, subjectUserID: userID, deviceID: deviceID,
		state: GroupMemberLeft, reason: reason, occupied: remaining,
	})
	// 离开者应断开媒体连接（其 token 本身未过期，主动踢出房间确保媒体立即停止）。
	s.removeParticipantAsync(latest.RoomName, identity)
	if ended {
		s.emitGroupEvent(ctx, latest, groupEvent{
			eventType: GroupEventEnded, state: 0, reason: "all_left", occupied: 0,
		})
		s.cleanupGroupRoom(latest.CallID, latest.RoomName)
		s.dispatchGroupCallRecordAsync(ctx, latest.CallID)
	}
	return latest, nil
}

// EndGroupCall 结束整场群通话。权限：发起者，或群主/群管理员。
// 结束后：禁止新成员加入（state=ended）、清理 LiveKit room、广播 rtc.group.ended、
// 只生成一条正式群通话记录消息（异步派发 + 补扫兜底，call_id 幂等）。
func (s *Service) EndGroupCall(ctx context.Context, callID, userID, reason string) (*GroupCall, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" {
		return nil, ErrInvalidArgs
	}
	if reason == "" {
		reason = "ended"
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, err
	}
	if !call.IsActive() {
		return nil, ErrCallTerminated
	}
	group, memberInfo, err := checkGroupMemberFrom(ctx, tx, call.GroupID, userID)
	if err != nil {
		return nil, err
	}
	if userID != call.InitiatorID && !memberInfo.IsOwnerOrAdmin() {
		return nil, ErrGroupCallForbidden
	}
	// 群已解散时，群会话不再接收新消息：本次记录直接标记永久失败(3)，避免补扫无限重试。
	msgStatus := msgStatusPending
	if group.IsDismissed() {
		msgStatus = msgStatusAbandoned
	}
	now := time.Now().UnixMilli()
	res, err := tx.Exec(ctx, `UPDATE rtc_group_calls
		SET state = $1, end_time = $2, end_reason = $3, update_time = $2,
		    msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
		WHERE call_id = $5 AND state = $6`,
		GroupCallStateEnded, now, reason, msgStatus, callID, GroupCallStateActive)
	if err != nil {
		return nil, err
	}
	if res.RowsAffected() == 0 {
		return nil, ErrCallTerminated
	}
	// 占名额的成员 → left；仍在邀请/已接受的成员 → timeout（通话已结束，未响应）。
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = 'call_ended', disconnect_deadline = 0, update_time = $2
		WHERE call_id = $3 AND join_state IN ($4, $5)`,
		GroupMemberLeft, now, callID, GroupMemberJoined, GroupMemberDisconnected); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = 'call_ended', update_time = $2
		WHERE call_id = $3 AND join_state IN ($4, $5, $6)`,
		GroupMemberTimeout, now, callID, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	s.emitGroupEvent(ctx, latest, groupEvent{
		eventType: GroupEventEnded, reason: reason, occupied: 0,
	})
	s.cleanupGroupRoom(latest.CallID, latest.RoomName)
	if msgStatus == msgStatusPending {
		s.dispatchGroupCallRecordAsync(ctx, callID)
	}
	return latest, nil
}

// RemoveGroupCallMember 管理员（发起者/群主/群管理员）把某个已加入成员移出群通话。
func (s *Service) RemoveGroupCallMember(ctx context.Context, callID, operatorID, targetUserID, reason string) (*GroupCall, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callID == "" || operatorID == "" || targetUserID == "" {
		return nil, ErrInvalidArgs
	}
	if reason == "" {
		reason = "removed_by_admin"
	}
	if operatorID == targetUserID {
		return nil, ErrInvalidArgs
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, err
	}
	if !call.IsActive() {
		return nil, ErrCallTerminated
	}
	_, operator, err := checkGroupMemberFrom(ctx, tx, call.GroupID, operatorID)
	if err != nil {
		return nil, err
	}
	if operatorID != call.InitiatorID && !operator.IsOwnerOrAdmin() {
		return nil, ErrGroupCallForbidden
	}
	m, err := getGroupMemberFrom(ctx, tx, callID, targetUserID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, ErrStateConflict
	}
	if m.JoinState == GroupMemberRemoved {
		// 幂等
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return s.GetGroupCall(ctx, callID)
	}
	if !m.JoinState.OccupiesSlot() {
		return nil, ErrStateConflict
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = $3, disconnect_deadline = 0, update_time = $2
		WHERE call_id = $4 AND user_id = $5`, GroupMemberRemoved, now, reason, callID, targetUserID); err != nil {
		return nil, err
	}
	remaining, err := countOccupiedGroupMembersFrom(ctx, tx, callID, "")
	if err != nil {
		return nil, err
	}
	ended := false
	if remaining == 0 {
		ended = true
		if _, err := tx.Exec(ctx, `UPDATE rtc_group_calls
			SET state = $1, end_time = $2, end_reason = 'all_left', update_time = $2,
			    msg_status = CASE WHEN msg_status = 0 THEN $3 ELSE msg_status END
			WHERE call_id = $4 AND state = $5`,
			GroupCallStateEnded, now, msgStatusPending, callID, GroupCallStateActive); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	s.emitGroupEvent(ctx, latest, groupEvent{
		eventType: GroupEventParticipantRemoved, subjectUserID: targetUserID, deviceID: m.DeviceID,
		state: GroupMemberRemoved, reason: reason, occupied: remaining,
	})
	s.removeParticipantAsync(latest.RoomName, m.ParticipantIdentity)
	if ended {
		s.emitGroupEvent(ctx, latest, groupEvent{
			eventType: GroupEventEnded, reason: "all_left", occupied: 0,
		})
		s.cleanupGroupRoom(latest.CallID, latest.RoomName)
		s.dispatchGroupCallRecordAsync(ctx, latest.CallID)
	}
	return latest, nil
}

// ReportGroupConnection 由客户端 SDK 上报媒体连接状态（disconnected / reconnected），
// 用于异常断线的宽限期与重连恢复：
//   - disconnected：joined → disconnected，记录 disconnect_deadline=now+宽限期，期间继续占名额；
//   - reconnected ：disconnected → joined（宽限期内恢复）；宽限已过（名额可能已被释放）返回
//     ErrStateConflict，客户端需要重新走 JoinGroupCall 原子占位。
// 同一设备外的其它设备无权上报。
func (s *Service) ReportGroupConnection(ctx context.Context, callID, userID, deviceID, state string) (*GroupCall, *GroupMember, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if callID == "" || userID == "" || deviceID == "" {
		return nil, nil, ErrInvalidArgs
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	call, err := lockGroupCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, nil, err
	}
	if !call.IsActive() {
		return nil, nil, ErrCallTerminated
	}
	m, err := getGroupMemberFrom(ctx, tx, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	if m == nil {
		return nil, nil, ErrStateConflict
	}
	if m.DeviceID != deviceID {
		return nil, nil, ErrDeviceUnauthorized
	}
	now := time.Now().UnixMilli()
	changed := false
	switch state {
	case "disconnected":
		if m.JoinState == GroupMemberJoined {
			if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
				SET join_state = $1, disconnect_deadline = $2, update_time = $3
				WHERE call_id = $4 AND user_id = $5`,
				GroupMemberDisconnected, now+s.cfg.DisconnectGraceMS(), now, callID, userID); err != nil {
				return nil, nil, err
			}
			changed = true
		} else if m.JoinState != GroupMemberDisconnected {
			return nil, nil, ErrStateConflict
		}
	case "reconnected":
		if m.JoinState == GroupMemberDisconnected {
			if m.DisconnectDeadline > 0 && m.DisconnectDeadline < now {
				return nil, nil, ErrStateConflict // 宽限期已过，需重新 join 占位
			}
			if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
				SET join_state = $1, disconnect_deadline = 0, update_time = $2,
				    last_media_event_time = GREATEST(last_media_event_time, $2)
				WHERE call_id = $3 AND user_id = $4`, GroupMemberJoined, now, callID, userID); err != nil {
				return nil, nil, err
			}
			changed = true
		} else if m.JoinState != GroupMemberJoined {
			return nil, nil, ErrStateConflict
		}
	default:
		return nil, nil, ErrInvalidArgs
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	latest, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, nil, err
	}
	member, err := getGroupMemberFrom(ctx, s.db.Pool, callID, userID)
	if err != nil {
		return nil, nil, err
	}
	if changed {
		s.emitGroupEvent(ctx, latest, groupEvent{
			eventType: GroupEventStateChanged, subjectUserID: userID, deviceID: deviceID,
			state: member.JoinState, reason: state, occupied: -1,
		})
	}
	return latest, member, nil
}

// GetGroupCall 读取群通话主记录（不做权限校验，内部使用）。
func (s *Service) GetGroupCall(ctx context.Context, callID string) (*GroupCall, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	return getGroupCallFrom(ctx, s.db.Pool, callID)
}

// GetGroupCallState 返回群通话当前状态与成员列表。只有该群成员可以查看。
func (s *Service) GetGroupCallState(ctx context.Context, callID, userID string) (*GroupCall, []*GroupMember, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	call, err := s.GetGroupCall(ctx, callID)
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := checkGroupMemberFrom(ctx, s.db.Pool, call.GroupID, userID); err != nil {
		return nil, nil, err
	}
	members, err := listGroupMembersFrom(ctx, s.db.Pool, callID)
	if err != nil {
		return nil, nil, err
	}
	return call, members, nil
}

// GetGroupCallParticipants 返回群通话成员列表（含各自加入状态）。只有该群成员可以查看。
func (s *Service) GetGroupCallParticipants(ctx context.Context, callID, userID string) ([]*GroupMember, error) {
	_, members, err := s.GetGroupCallState(ctx, callID, userID)
	return members, err
}

// OccupiedParticipants 返回群通话当前占用名额的用户数（joined + disconnected）。
func (s *Service) OccupiedParticipants(ctx context.Context, callID string) (int, error) {
	if s.db == nil {
		return 0, ErrRTCDisabled
	}
	return countOccupiedGroupMembersFrom(ctx, s.db.Pool, callID, "")
}

// ListIncomingGroupCalls 返回当前用户被邀请（ringing/invited）且仍在进行的群通话。
func (s *Service) ListIncomingGroupCalls(ctx context.Context, userID string) ([]*GroupCall, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT c.call_id, c.group_id, c.room_name, c.call_type, c.initiator_id, c.initiator_device, c.state,
		       c.max_participants, c.created_time, c.started_time, c.end_time, c.end_reason, c.room_cleaned,
		       c.msg_status, c.msg_attempts, c.message_id, c.message_time, c.update_time
		  FROM rtc_group_calls c
		  JOIN rtc_group_call_members m ON m.call_id = c.call_id
		 WHERE m.user_id = $1 AND m.join_state IN ($2, $3) AND c.state = $4
		 ORDER BY c.created_time DESC LIMIT 20`,
		userID, GroupMemberInvited, GroupMemberRinging, GroupCallStateActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*GroupCall
	for rows.Next() {
		c, err := scanGroupCall(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// groupCallTrackDump 仅用于日志调试：把参与者身份压缩成列表。
func groupCallIdentityList(members []*GroupMember) string {
	var b strings.Builder
	for _, m := range members {
		if m.JoinState.OccupiesSlot() {
			b.WriteString(m.UserID)
			b.WriteString("=")
			b.WriteString(m.ParticipantIdentity)
			b.WriteString(";")
		}
	}
	return b.String()
}