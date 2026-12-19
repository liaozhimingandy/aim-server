package rtc

import (
	"context"
	"errors"
	"time"

	"aim/aim-server/pkg/common/prommetrics"
	"github.com/aim-im/aim-tools/log"
	"github.com/jackc/pgx/v5"
)

const (
	reconcileLeaseName = "media_reconcile"
	// reconcileLeaseTTLMS 是 leader 租约时长：大于一轮对账的最长耗时（LiveKit 查询超时 + DB 操作）。
	// 相比会话级 advisory lock，租约在进程崩溃/旧连接僵死时会自动过期，不会永久阻塞其它实例。
	reconcileLeaseTTLMS = int64(30_000)
)

func anomalyKey(kind, room, suffix string) string {
	key := kind + ":" + room
	if suffix != "" {
		key += ":" + suffix
	}
	return key
}

func truncateErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}

// upsertAnomaly 写入/更新对账异常记录：resolved=false 表示 open（需要人工关注并告警），
// resolved=true 表示已自动修复或已处理（保留审计记录）。同一 anomaly_key 只保留一行并累加 occurrences。
func (s *Service) upsertAnomaly(ctx context.Context, key, kind, callID string, callKind int16, groupID, room, detail string, resolved bool) {
	if s.db == nil || key == "" {
		return
	}
	now := time.Now().UnixMilli()
	status := int16(0)
	var resolvedAt int64
	if resolved {
		status = 1
		resolvedAt = now
	}
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO rtc_reconcile_anomalies
			(anomaly_key, kind, call_id, call_kind, group_id, room_name, detail, status, occurrences,
			 created_at, last_seen_at, resolved_at, update_time)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $9, $10, $9)
		ON CONFLICT (anomaly_key) DO UPDATE
		   SET detail = EXCLUDED.detail,
		       status = EXCLUDED.status,
		       occurrences = rtc_reconcile_anomalies.occurrences + 1,
		       last_seen_at = EXCLUDED.last_seen_at,
		       resolved_at = CASE WHEN EXCLUDED.status = 1 THEN EXCLUDED.resolved_at ELSE 0 END,
		       update_time = EXCLUDED.update_time`,
		key, kind, callID, callKind, groupID, room, detail, status, now, resolvedAt); err != nil {
		log.ZWarn(ctx, "upsert rtc reconcile anomaly failed", err, "anomalyKey", key, "callID", callID, "roomName", room)
	}
}

// resolveAnomaly 把指定 key 的未决异常（open）标记为已解决；已是 resolved 时不重复更新时间。
func (s *Service) resolveAnomaly(ctx context.Context, key string) {
	if s.db == nil || key == "" {
		return
	}
	now := time.Now().UnixMilli()
	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_reconcile_anomalies
		   SET status = 1, resolved_at = $2, update_time = $2
		 WHERE anomaly_key = $1 AND status = 0`, key, now); err != nil {
		log.ZWarn(ctx, "resolve rtc reconcile anomaly failed", err, "anomalyKey", key)
	}
}

func (s *Service) bumpMissing(key string) int {
	s.reconMu.Lock()
	defer s.reconMu.Unlock()
	if s.reconMissing == nil {
		s.reconMissing = make(map[string]int)
	}
	s.reconMissing[key]++
	return s.reconMissing[key]
}

func (s *Service) resetMissing(key string) {
	s.reconMu.Lock()
	delete(s.reconMissing, key)
	s.reconMu.Unlock()
}

func (s *Service) clearMissing(key string) { s.resetMissing(key) }

// reconcileLoop 是主动对账后台任务：按配置周期执行，多实例通过 PostgreSQL 会话级 advisory lock
// 选出 leader，只有 leader 执行本轮对账（查询失败/退出后锁自动释放，其它实例下一轮接管）。
func (s *Service) reconcileLoop(ctx context.Context) {
	interval := time.Duration(s.cfg.Reconcile.EffectiveIntervalSeconds()) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	first := time.NewTimer(2 * time.Second)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
			s.reconcileOnceAsLeader(ctx)
		case <-ticker.C:
			s.reconcileOnceAsLeader(ctx)
		}
	}
}

// claimReconcileLease 通过 PostgreSQL 单行租约选出本轮对账的唯一执行者：
//   - INSERT 首次创建；并发冲突时 ON CONFLICT DO UPDATE 仅在租约已过期或持有者是自己时才续租；
//   - 只有一个实例能拿到 RETURNING 行，其余实例本轮直接跳过；
//   - 进程崩溃/旧连接僵死时租约按 lease_until 自动过期，不会像会话级 advisory lock 那样永久泄漏。
func (s *Service) claimReconcileLease(ctx context.Context) (bool, func()) {
	if s.reconOwner == "" {
		return false, nil
	}
	now := time.Now().UnixMilli()
	ttl := reconcileLeaseTTLMS
	if iv := int64(s.cfg.Reconcile.EffectiveIntervalSeconds()) * 1000; iv*2 > ttl {
		ttl = iv * 2
	}
	var owner string
	err := s.db.Pool.QueryRow(ctx, `
		INSERT INTO rtc_reconcile_lease (name, owner, lease_until, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (name) DO UPDATE
		   SET owner = EXCLUDED.owner, lease_until = EXCLUDED.lease_until, updated_at = EXCLUDED.updated_at
		 WHERE rtc_reconcile_lease.lease_until <= $4 OR rtc_reconcile_lease.owner = EXCLUDED.owner
		RETURNING owner`, reconcileLeaseName, s.reconOwner, now+ttl, now).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // 其它实例持有有效租约：本轮跳过
	}
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile claim lease failed", err, "reconciliationStatus", "lease_claim_failed")
		return false, nil
	}
	if owner != s.reconOwner {
		return false, nil
	}
	release := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, rerr := s.db.Pool.Exec(rctx, `
			UPDATE rtc_reconcile_lease SET lease_until = 0, updated_at = $3
			 WHERE name = $1 AND owner = $2`, reconcileLeaseName, s.reconOwner, time.Now().UnixMilli()); rerr != nil {
			log.ZWarn(rctx, "rtc reconcile release lease failed", rerr, "reconciliationStatus", "lease_release_failed")
		}
	}
	return true, release
}

func (s *Service) reconcileOnceAsLeader(ctx context.Context) {
	got, release := s.claimReconcileLease(ctx)
	if !got {
		return
	}
	defer release()
	// 绝对兜底先于 LiveKit 查询执行：它是纯 DB 操作，即使 LiveKit 不可用、Webhook 长期失效，
	// 也要保证活跃通话不会因为「查不到证据」而永久滞留，把双方永久卡在 RTCCallBusy。
	s.sweepStaleActiveCalls(ctx)
	s.sweepStaleActiveGroups(ctx)
	s.runReconcile(ctx)
}

type activeSingleRoom struct {
	callID     string
	room       string
	state      CallState
	createTime int64 // epoch 毫秒，用于按时长放宽 Room 缺失判定
}

type activeGroupRoom struct {
	callID      string
	room        string
	groupID     string
	createdTime int64 // epoch 毫秒，用于按时长放宽 Room 缺失判定
}

// loadActiveSingleRooms / loadActiveGroupRooms 只读取 AIM 业务状态仍处于活跃态的通话。
func (s *Service) loadActiveSingleRooms(ctx context.Context) ([]activeSingleRoom, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT call_id, room_name, state, create_time FROM rtc_calls
		 WHERE state IN ($1, $2, $3) ORDER BY create_time ASC LIMIT 200`,
		StateInitiating, StateRinging, StateConnected)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeSingleRoom
	for rows.Next() {
		var r activeSingleRoom
		if err := rows.Scan(&r.callID, &r.room, &r.state, &r.createTime); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) loadActiveGroupRooms(ctx context.Context) ([]activeGroupRoom, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT call_id, room_name, group_id, created_time FROM rtc_group_calls
		 WHERE state = $1 ORDER BY created_time ASC LIMIT 200`, GroupCallStateActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeGroupRoom
	for rows.Next() {
		var r activeGroupRoom
		if err := rows.Scan(&r.callID, &r.room, &r.groupID, &r.createdTime); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// hasRoomEvidence 判断一场活跃通话的 LiveKit Room 是否「曾经真实存在过」：
//   - 收到并成功处理过该 call 的 room_started（outcome=room_registered）Webhook；或
//   - 群成员被真实 LiveKit Webhook 更新过媒体事件水位（last_media_event_time>0 且 last_media_event_id 非空）。
//
// 仅由客户端 SDK 上报 report_connection 更新的 last_media_event_time（last_media_event_id 为空）
// 不代表 LiveKit Room 曾存在（例如只有 HTTP API join、从未连接媒体的场景），不作为缺失判定证据。
// 只有存在证据时才允许在连续多轮查询不到 Room 后判定 room_missing 并自动终结，
// 避免把「刚创建、首个参与者尚未连入 LiveKit、Room 还未自动创建」的正常通话误判缺失。
func (s *Service) hasRoomEvidence(ctx context.Context, callID string, kind int16) bool {
	var exists bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM rtc_webhook_events
			 WHERE call_id = $1 AND event_type = 'room_started' AND status = $2 AND outcome = 'room_registered'
		)`, callID, webhookStatusDone).Scan(&exists)
	if err == nil && exists {
		return true
	}
	if kind == callKindGroup {
		var memberEv bool
		if e := s.db.Pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM rtc_group_call_members
			               WHERE call_id = $1 AND last_media_event_time > 0 AND COALESCE(last_media_event_id, '') <> '')`,
			callID).Scan(&memberEv); e == nil && memberEv {
			return true
		}
	}
	return false
}

// runReconcile 执行一轮主动对账：
//  1. 查询 LiveKit 全部 Room（查询失败只记录异常与指标，不做任何业务变更）；
//  2. 校验 AIM 活跃通话的 Room 是否缺失（连续 MissingRounds 轮 + 存在历史证据才自动终结）；
//  3. 逐个 AIM 前缀 Room 校验：终态泄漏清理、成员与实际 Participant 一致性、非法 Participant 移除；
//  4. 更新活动通话/Room/Participant 指标。
func (s *Service) runReconcile(ctx context.Context) {
	if s.db == nil || s.cfg.LiveKitAPIKey == "" {
		return
	}
	lkTimeout := time.Duration(s.cfg.Reconcile.EffectiveQueryTimeoutSeconds()) * time.Second
	qctx, cancel := context.WithTimeout(ctx, lkTimeout)
	rooms, err := s.ListRooms(qctx)
	cancel()
	if err != nil {
		prommetrics.RTCReconcileInconsistencyInc("livekit_query_failed")
		s.upsertAnomaly(ctx, anomalyKey("livekit_query_failed", "", ""), "livekit_query_failed", "", callKindUnknown, "", "",
			"livekit ListRooms failed: "+truncateErr(err), false)
		log.ZWarn(ctx, "rtc reconcile livekit query failed, no call state changed", err,
			"reconciliationStatus", "livekit_query_failed", "errorCode", "livekit_query_failed")
		return
	}
	s.resolveAnomaly(ctx, anomalyKey("livekit_query_failed", "", ""))
	prommetrics.RTCReconcileRunsInc()

	roomSet := make(map[string]struct{}, len(rooms))
	for _, room := range rooms {
		roomSet[room] = struct{}{}
	}
	prommetrics.RTCSetLiveKitRooms(len(rooms))

	singleActive, err := s.loadActiveSingleRooms(ctx)
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile load active single calls failed", err, "reconciliationStatus", "db_error")
		return
	}
	groupActive, err := s.loadActiveGroupRooms(ctx)
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile load active group calls failed", err, "reconciliationStatus", "db_error")
		return
	}
	prommetrics.RTCSetActiveCalls("single", len(singleActive))
	prommetrics.RTCSetActiveCalls("group", len(groupActive))

	s.reconcileActiveSingleRooms(ctx, singleActive, roomSet)
	s.reconcileActiveGroupRooms(ctx, groupActive, roomSet)

	singleParts, groupParts := 0, 0
	for _, room := range rooms {
		kind, n := s.reconcileRoom(ctx, room)
		switch kind {
		case callKindSingle:
			singleParts += n
		case callKindGroup:
			groupParts += n
		}
	}
	prommetrics.RTCSetActiveParticipants("single", singleParts)
	prommetrics.RTCSetActiveParticipants("group", groupParts)
	log.ZInfo(ctx, "rtc reconcile round done", "reconciliationStatus", "completed",
		"livekitRooms", len(rooms), "activeSingle", len(singleActive), "activeGroup", len(groupActive),
		"singleParticipants", singleParts, "groupParticipants", groupParts)
}

func (s *Service) reconcileActiveSingleRooms(ctx context.Context, active []activeSingleRoom, roomSet map[string]struct{}) {
	threshold := s.cfg.Reconcile.EffectiveMissingRounds()
	for _, c := range active {
		if _, ok := roomSet[c.room]; ok {
			s.resetMissing("room:" + c.room)
			s.resolveAnomaly(ctx, anomalyKey("room_missing", c.room, ""))
			continue
		}
		// 证据门槛只在通话"还年轻"时强制生效：刚创建的通话首个参与者可能尚未连入 LiveKit，
		// Room 还没被自动创建，此时查不到属于正常现象，必须保守跳过。
		// 超过 evidenceGraceSeconds 后仍查不到 Room，只可能是通话已经死了；即便 Webhook 从未上报
		// （未配置/丢包/网络不通）也必须计入缺失，否则活跃通话会永久卡在这里。
		age := time.Duration(time.Now().UnixMilli()-c.createTime) * time.Millisecond
		if !shouldCountRoomMissingByAge(s.hasRoomEvidence(ctx, c.callID, callKindSingle), age,
			time.Duration(s.cfg.Reconcile.EffectiveEvidenceGraceSeconds())*time.Second) {
			// 从未观测到 Room 存在且仍在宽限期内：保守跳过，不能误判缺失。
			s.resetMissing("room:" + c.room)
			continue
		}
		key := "room:" + c.room
		rounds := s.bumpMissing(key)
		if rounds < threshold {
			log.ZInfo(ctx, "rtc single call room missing, waiting confirmation", "callID", c.callID, "roomName", c.room,
				"rounds", rounds, "reconciliationStatus", "room_missing_pending")
			continue
		}
		call, err := getCallFrom(ctx, s.db.Pool, c.callID)
		if err != nil {
			log.ZWarn(ctx, "rtc reconcile load single call failed", err, "callID", c.callID)
			continue
		}
		updated, err := s.finalizeSingleCallFromMedia(ctx, call, "room_missing")
		if err != nil {
			log.ZWarn(ctx, "rtc reconcile finalize single call failed", err, "callID", c.callID)
			continue
		}
		s.clearMissing(key)
		if updated == nil {
			continue // 已被并发终结
		}
		s.markRoomCleanupDone(ctx, c.callID, callKindSingle, c.room)
		s.emit(updated, "call_failed", "room_missing")
		s.dispatchCallRecordAsync(ctx, updated.CallID)
		prommetrics.RTCReconcileInconsistencyInc("room_missing")
		s.upsertAnomaly(ctx, anomalyKey("room_missing", c.room, ""), "room_missing", c.callID, callKindSingle, "", c.room,
			"active single call room missing in LiveKit after "+itoa(rounds)+" rounds; finalized failed(room_missing)", true)
		log.ZWarn(ctx, "rtc single call finalized due to room missing", nil, "callID", c.callID, "roomName", c.room,
			"reconciliationStatus", "room_missing_fixed", "errorCode", "room_missing")
		s.resolveAnomaly(ctx, anomalyKey("cleanup_exhausted", c.room, ""))
	}
}

func (s *Service) reconcileActiveGroupRooms(ctx context.Context, active []activeGroupRoom, roomSet map[string]struct{}) {
	threshold := s.cfg.Reconcile.EffectiveMissingRounds()
	for _, c := range active {
		if _, ok := roomSet[c.room]; ok {
			s.resetMissing("room:" + c.room)
			s.resolveAnomaly(ctx, anomalyKey("room_missing", c.room, ""))
			continue
		}
		// 与单聊一致：证据门槛只对"年轻"通话生效，超过宽限期后 Room 缺失本身即可推进终结。
		age := time.Duration(time.Now().UnixMilli()-c.createdTime) * time.Millisecond
		if !shouldCountRoomMissingByAge(s.hasRoomEvidence(ctx, c.callID, callKindGroup), age,
			time.Duration(s.cfg.Reconcile.EffectiveEvidenceGraceSeconds())*time.Second) {
			s.resetMissing("room:" + c.room)
			continue
		}
		key := "room:" + c.room
		rounds := s.bumpMissing(key)
		if rounds < threshold {
			log.ZInfo(ctx, "rtc group call room missing, waiting confirmation", "callID", c.callID, "roomName", c.room,
				"rounds", rounds, "reconciliationStatus", "room_missing_pending")
			continue
		}
		call, err := getGroupCallFrom(ctx, s.db.Pool, c.callID)
		if err != nil {
			log.ZWarn(ctx, "rtc reconcile load group call failed", err, "callID", c.callID)
			continue
		}
		applied, err := s.finalizeGroupCallFromMedia(ctx, call, "room_missing", 0)
		if err != nil {
			log.ZWarn(ctx, "rtc reconcile finalize group call failed", err, "callID", c.callID)
			continue
		}
		s.clearMissing(key)
		if applied {
			s.markRoomCleanupDone(ctx, c.callID, callKindGroup, c.room)
		}
		prommetrics.RTCReconcileInconsistencyInc("room_missing")
		s.upsertAnomaly(ctx, anomalyKey("room_missing", c.room, ""), "room_missing", c.callID, callKindGroup, c.groupID, c.room,
			"active group call room missing in LiveKit after "+itoa(rounds)+" rounds; finalized ended(room_missing)", true)
		log.ZWarn(ctx, "rtc group call finalized due to room missing", nil, "callID", c.callID, "roomName", c.room,
			"userID", "", "reconciliationStatus", "room_missing_fixed", "errorCode", "room_missing")
		s.resolveAnomaly(ctx, anomalyKey("cleanup_exhausted", c.room, ""))
	}
}

func (s *Service) isRoomCleanupDone(ctx context.Context, callID string) bool {
	var status int16
	err := s.db.Pool.QueryRow(ctx, `SELECT status FROM rtc_room_cleanup WHERE call_id = $1`, callID).Scan(&status)
	return err == nil && status == cleanupStatusCleaned
}

// reconcileRoom 校验单个 LiveKit Room，并返回 (call_kind, 观察到的 Participant 数量)。
func (s *Service) reconcileRoom(ctx context.Context, room string) (int16, int) {
	kind, callID, ok := s.parseRoomName(room)
	if !ok {
		// 非 AIM 命名空间（或格式不符）：绝不删除、不修改、不产生异常噪声。
		return callKindUnknown, 0
	}
	switch kind {
	case callKindGroup:
		return s.reconcileGroupRoom(ctx, room, callID)
	case callKindSingle:
		return s.reconcileSingleRoom(ctx, room, callID)
	}
	return callKindUnknown, 0
}

func (s *Service) handleLeakedRoom(ctx context.Context, room string, kind int16, callID, groupID string) (int16, int) {
	// AIM 业务已终态但 LiveKit Room 仍存在：重新武装清理队列并立即尝试一次 DeleteRoom。
	// 删除前已核对 Room 与 AIM 记录对应关系（callID/room_name 匹配），不是按名称前缀盲删。
	// 注意：同一 call 的清理记录可能此前已 status=cleaned（例如 Room 被外部重建），
	// 此时必须把队列重置为 pending 并重新尝试删除，否则 processRoomCleanup 会直接跳过。
	prommetrics.RTCReconcileInconsistencyInc("room_leaked_after_end")
	now := time.Now().UnixMilli()
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO rtc_room_cleanup (call_id, call_kind, room_name, status, attempts, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 0, $5, $5)
		ON CONFLICT (call_id) DO UPDATE
		   SET status = $4, room_name = EXCLUDED.room_name, attempts = 0, last_error = '',
		       flagged_manual = false, next_retry_at = 0, cleaned_at = 0, updated_at = $5
		 WHERE rtc_room_cleanup.status = $6`,
		callID, kind, room, cleanupStatusPending, now, cleanupStatusCleaned); err != nil {
		log.ZWarn(ctx, "rearm rtc room cleanup failed", err, "callID", callID, "roomName", room)
	}
	if kind == callKindGroup {
		if _, err := s.db.Pool.Exec(ctx, `
			UPDATE rtc_group_calls SET room_cleaned = false WHERE call_id = $1 AND state = $2`,
			callID, GroupCallStateEnded); err != nil {
			log.ZWarn(ctx, "mark group room_cleaned false before leaked cleanup failed", err, "callID", callID, "roomName", room)
		}
	}
	s.enqueueRoomCleanup(callID, kind, room)
	pctx, cancel := context.WithTimeout(ctx, roomCleanupTimeout+time.Second)
	s.processRoomCleanup(pctx, callID)
	cancel()
	cleaned := s.isRoomCleanupDone(ctx, callID)
	s.upsertAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""), "room_leaked_after_end", callID, kind, groupID, room,
		"ended call room still exists in LiveKit; cleanup attempted", cleaned)
	log.ZInfo(ctx, "rtc leaked room cleanup attempted", "callID", callID, "roomName", room,
		"cleanupStatus", map[bool]string{true: "cleaned", false: "retry_pending"}[cleaned],
		"reconciliationStatus", "room_leaked_after_end")
	return kind, 0
}

func (s *Service) reconcileGroupRoom(ctx context.Context, room, callID string) (int16, int) {
	call, err := getGroupCallFrom(ctx, s.db.Pool, callID)
	if errors.Is(err, ErrGroupCallNotFound) {
		prommetrics.RTCReconcileInconsistencyInc("unknown_room")
		s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, callKindGroup, "", room,
			"livekit room has AIM group prefix but no AIM group call record", false)
		log.ZWarn(ctx, "rtc reconcile found unknown AIM room, not deleted", nil, "roomName", room,
			"reconciliationStatus", "unknown_room", "errorCode", "unknown_room")
		return callKindGroup, 0
	}
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile load group call failed", err, "callID", callID, "roomName", room)
		return callKindGroup, 0
	}
	if call.RoomName != room {
		s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, callKindGroup, call.GroupID, room,
			"livekit room name does not match AIM group call room_name", false)
		return callKindGroup, 0
	}
	if !call.IsActive() {
		return s.handleLeakedRoom(ctx, room, callKindGroup, callID, call.GroupID)
	}

	lkTimeout := time.Duration(s.cfg.Reconcile.EffectiveQueryTimeoutSeconds()) * time.Second
	pctx, cancel := context.WithTimeout(ctx, lkTimeout)
	parts, err := s.ListParticipants(pctx, room)
	cancel()
	if err != nil {
		// 单次 LiveKit 查询失败：只记录异常，绝不据此修改任何成员状态或结束通话。
		log.ZWarn(ctx, "rtc reconcile list participants failed, skip room", err, "callID", callID, "roomName", room,
			"reconciliationStatus", "livekit_query_failed", "errorCode", "livekit_query_failed")
		return callKindGroup, 0
	}
	liveSet := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		if p.Identity != "" {
			liveSet[p.Identity] = struct{}{}
		}
	}
	members, err := listGroupMembersFrom(ctx, s.db.Pool, callID)
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile load group members failed", err, "callID", callID, "roomName", room)
		return callKindGroup, len(parts)
	}
	now := time.Now().UnixMilli()
	threshold := s.cfg.Reconcile.EffectiveMissingRounds()
	occupied := 0
	for _, m := range members {
		if m.JoinState.OccupiesSlot() {
			occupied++
		}
		switch m.JoinState {
		case GroupMemberJoined:
			if _, ok := liveSet[m.ParticipantIdentity]; ok {
				delete(liveSet, m.ParticipantIdentity)
				s.resetMissing("part:" + callID + ":" + m.UserID)
				s.resolveAnomaly(ctx, anomalyKey("participant_missing", room, m.UserID))
				continue
			}
			key := "part:" + callID + ":" + m.UserID
			rounds := s.bumpMissing(key)
			if rounds < threshold {
				continue
			}
			deadline := now + s.cfg.DisconnectGraceMS()
			// 二次确认后仍不在 LiveKit：按媒体异常断开处理（进入宽限期占名额，不直接判永久离开）。
			tag, uerr := s.db.Pool.Exec(ctx, `
				UPDATE rtc_group_call_members
				   SET join_state = $4, disconnect_deadline = $5,
				       last_media_event_time = GREATEST(last_media_event_time, $6), update_time = $6
				 WHERE call_id = $1 AND user_id = $2 AND join_state = $7 AND participant_identity = $3`,
				callID, m.UserID, m.ParticipantIdentity, GroupMemberDisconnected, deadline, now, GroupMemberJoined)
			if uerr != nil {
				log.ZWarn(ctx, "rtc reconcile mark participant missing failed", uerr, "callID", callID, "userID", m.UserID)
				continue
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			s.clearMissing(key)
			s.emitGroupEvent(ctx, call, groupEvent{
				eventType: GroupEventStateChanged, subjectUserID: m.UserID, deviceID: m.DeviceID,
				state: GroupMemberDisconnected, reason: "reconcile_participant_missing", occupied: -1,
			})
			prommetrics.RTCReconcileInconsistencyInc("participant_missing")
			prommetrics.RTCParticipantAbnormalDisconnectInc()
			s.upsertAnomaly(ctx, anomalyKey("participant_missing", room, m.UserID), "participant_missing", callID, callKindGroup, call.GroupID, room,
				"member joined in AIM but absent in LiveKit for "+itoa(rounds)+" rounds; marked disconnected(grace)", true)
			log.ZWarn(ctx, "rtc participant missing in LiveKit marked disconnected", nil,
				"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
				"participantIdentity", m.ParticipantIdentity, "reconciliationStatus", "participant_missing_fixed")
		case GroupMemberDisconnected:
			if _, ok := liveSet[m.ParticipantIdentity]; ok {
				if m.DisconnectDeadline > 0 && m.DisconnectDeadline < now {
					// 宽限期已过：不自动复活，等待 sweeper 释放名额或客户端重新 join 原子占位。
					continue
				}
				tag, uerr := s.db.Pool.Exec(ctx, `
					UPDATE rtc_group_call_members
					   SET join_state = $4, disconnect_deadline = 0,
					       last_media_event_time = GREATEST(last_media_event_time, $5), update_time = $5
					 WHERE call_id = $1 AND user_id = $2 AND join_state = $6 AND participant_identity = $3`,
					callID, m.UserID, m.ParticipantIdentity, GroupMemberJoined, now, GroupMemberDisconnected)
				if uerr == nil {
					delete(liveSet, m.ParticipantIdentity)
					if tag.RowsAffected() > 0 {
						s.emitGroupEvent(ctx, call, groupEvent{
							eventType: GroupEventStateChanged, subjectUserID: m.UserID, deviceID: m.DeviceID,
							state: GroupMemberJoined, reason: "reconcile_participant_present", occupied: -1,
						})
						prommetrics.RTCReconcileInconsistencyInc("participant_present_healed")
						s.upsertAnomaly(ctx, anomalyKey("participant_present", room, m.UserID), "participant_present", callID, callKindGroup, call.GroupID, room,
							"member disconnected in AIM but present in LiveKit; restored joined", true)
						log.ZInfo(ctx, "rtc participant present in LiveKit restored joined",
							"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
							"participantIdentity", m.ParticipantIdentity, "reconciliationStatus", "participant_present_fixed")
					}
				}
			}
		}
	}
	// LiveKit 中存在但 AIM 成员表没有任何占位身份对应的 Participant：非法/残留参与者，主动移除。
	for identity := range liveSet {
		kctx, kcancel := context.WithTimeout(ctx, lkTimeout)
		kerr := s.RemoveParticipant(kctx, room, identity)
		kcancel()
		prommetrics.RTCReconcileInconsistencyInc("unexpected_participant")
		s.upsertAnomaly(ctx, anomalyKey("unexpected_participant", room, identity), "unexpected_participant", callID, callKindGroup, call.GroupID, room,
			"participant present in LiveKit but not an AIM occupied member identity; removed", true)
		log.ZWarn(ctx, "rtc reconcile removed unexpected participant", kerr,
			"callID", callID, "roomName", room, "participantIdentity", identity,
			"reconciliationStatus", "unexpected_participant_removed")
	}
	if len(parts) != occupied {
		prommetrics.RTCReconcileInconsistencyInc("count_mismatch")
		s.upsertAnomaly(ctx, anomalyKey("count_mismatch", room, ""), "count_mismatch", callID, callKindGroup, call.GroupID, room,
			"livekit participant count ("+itoa(len(parts))+") != AIM occupied member count ("+itoa(occupied)+")", false)
		log.ZWarn(ctx, "rtc reconcile participant count mismatch", nil, "callID", callID, "roomName", room,
			"liveParticipants", len(parts), "occupiedMembers", occupied, "reconciliationStatus", "count_mismatch")
	} else {
		s.resolveAnomaly(ctx, anomalyKey("count_mismatch", room, ""))
	}
	s.resolveAnomaly(ctx, anomalyKey("unknown_room", room, ""))
	return callKindGroup, len(parts)
}

func (s *Service) reconcileSingleRoom(ctx context.Context, room, callID string) (int16, int) {
	call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
	if errors.Is(err, ErrCallNotFound) {
		prommetrics.RTCReconcileInconsistencyInc("unknown_room")
		s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, callKindSingle, "", room,
			"livekit room has AIM single prefix but no AIM call record", false)
		log.ZWarn(ctx, "rtc reconcile found unknown single room, not deleted", nil, "roomName", room,
			"reconciliationStatus", "unknown_room", "errorCode", "unknown_room")
		return callKindSingle, 0
	}
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile load single call failed", err, "callID", callID, "roomName", room)
		return callKindSingle, 0
	}
	if call.RoomName != room {
		s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, callKindSingle, "", room,
			"livekit room name does not match AIM single call room_name", false)
		return callKindSingle, 0
	}
	if !call.IsActive() {
		return s.handleLeakedRoom(ctx, room, callKindSingle, callID, "")
	}
	lkTimeout := time.Duration(s.cfg.Reconcile.EffectiveQueryTimeoutSeconds()) * time.Second
	pctx, cancel := context.WithTimeout(ctx, lkTimeout)
	parts, err := s.ListParticipants(pctx, room)
	cancel()
	if err != nil {
		log.ZWarn(ctx, "rtc reconcile list single participants failed, skip room", err, "callID", callID, "roomName", room,
			"reconciliationStatus", "livekit_query_failed", "errorCode", "livekit_query_failed")
		return callKindSingle, 0
	}
	live := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		if p.Identity != "" {
			live[p.Identity] = struct{}{}
		}
	}
	valid := make(map[string]struct{}, 2)
	if call.CallerDevice != "" {
		valid[participantIdentity(call.CallerID, call.CallerDevice)] = struct{}{}
	}
	calleeIdentity := ""
	if call.State == StateConnected && call.CalleeDevice != "" {
		calleeIdentity = participantIdentity(call.CalleeID, call.CalleeDevice)
		valid[calleeIdentity] = struct{}{}
	}
	for identity := range live {
		if _, ok := valid[identity]; ok {
			continue
		}
		kctx, kcancel := context.WithTimeout(ctx, lkTimeout)
		kerr := s.RemoveParticipant(kctx, room, identity)
		kcancel()
		prommetrics.RTCReconcileInconsistencyInc("unexpected_participant")
		s.upsertAnomaly(ctx, anomalyKey("unexpected_participant", room, identity), "unexpected_participant", callID, callKindSingle, "", room,
			"single call participant identity not in AIM call record; removed", true)
		log.ZWarn(ctx, "rtc reconcile removed unexpected single participant", kerr,
			"callID", callID, "roomName", room, "participantIdentity", identity,
			"reconciliationStatus", "unexpected_participant_removed")
	}
	// 已接听的被叫连续多轮不在媒体房间：记录异常供人工关注，但绝不自动结束通话。
	if calleeIdentity != "" {
		key := "single:" + callID + ":callee"
		if _, ok := live[calleeIdentity]; ok {
			s.resetMissing(key)
			s.resolveAnomaly(ctx, anomalyKey("single_participant_missing", room, calleeIdentity))
		} else {
			rounds := s.bumpMissing(key)
			if rounds >= s.cfg.Reconcile.EffectiveMissingRounds() {
				prommetrics.RTCReconcileInconsistencyInc("single_participant_missing")
				s.upsertAnomaly(ctx, anomalyKey("single_participant_missing", room, calleeIdentity), "single_participant_missing", callID, callKindSingle, "", room,
					"accepted callee absent in LiveKit media room for "+itoa(rounds)+" rounds (not auto-ended)", false)
				log.ZWarn(ctx, "rtc reconcile callee missing in LiveKit", nil,
					"callID", callID, "roomName", room, "participantIdentity", calleeIdentity,
					"reconciliationStatus", "single_participant_missing")
			}
		}
	}
	s.resolveAnomaly(ctx, anomalyKey("unknown_room", room, ""))
	return callKindSingle, len(parts)
}