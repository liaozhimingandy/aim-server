package rtc

import (
	"context"
	"errors"
	"time"

	"aim/aim-server/pkg/common/prommetrics"
	"github.com/aim-im/aim-tools/log"
	"github.com/jackc/pgx/v5"
)

// Room 清理队列状态（rtc_room_cleanup.status）。
const (
	cleanupStatusPending int16 = 0 // 待清理 / 重试中
	cleanupStatusCleaned int16 = 1 // 已确认清理完成
)

// cleanupBackoffMS 计算第 attempts 次失败后的退避时长：base * 2^(attempts-1)，封顶 300s。
func cleanupBackoffMS(attempts int, baseSeconds int) int64 {
	if attempts < 1 {
		attempts = 1
	}
	if baseSeconds <= 0 {
		baseSeconds = 10
	}
	shift := attempts - 1
	if shift > 10 {
		shift = 10
	}
	sec := int64(baseSeconds) << uint(shift)
	if sec > 300 {
		sec = 300
	}
	return sec * 1000
}

// roomCleanupEffectiveMaxAttempts 返回清理重试上限（默认 8）。
func (s *Service) roomCleanupEffectiveMaxAttempts() int {
	return s.cfg.Reconcile.EffectiveCleanupMaxAttempts()
}

// cleanupRoom 是单人通话终态后的 room 清理入口：先登记持久化待清理记录，再异步尝试删除；
// 失败由 sweepRoomCleanup 持续重试（服务重启后从 rtc_room_cleanup 恢复）。
func (s *Service) cleanupRoom(callID, room string) {
	if room == "" {
		return
	}
	s.enqueueRoomCleanup(callID, callKindSingle, room)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), roomCleanupTimeout+time.Second)
		defer cancel()
		s.processRoomCleanup(ctx, callID)
	}()
}

// enqueueAndProcessRoomCleanup 供群通话终态清理复用（同步登记 + 异步处理）。
func (s *Service) enqueueAndProcessRoomCleanup(callID string, kind int16, room string) {
	if room == "" {
		return
	}
	s.enqueueRoomCleanup(callID, kind, room)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), roomCleanupTimeout+time.Second)
		defer cancel()
		s.processRoomCleanup(ctx, callID)
	}()
}

// enqueueRoomCleanup 幂等登记待清理 Room（同一 call_id 只登记一次）。
func (s *Service) enqueueRoomCleanup(callID string, kind int16, room string) {
	if s.db == nil || callID == "" || room == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	now := time.Now().UnixMilli()
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO rtc_room_cleanup (call_id, call_kind, room_name, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $5)
		ON CONFLICT (call_id) DO NOTHING`, callID, kind, room, cleanupStatusPending, now); err != nil {
		log.ZWarn(ctx, "enqueue rtc room cleanup failed", err, "callID", callID, "roomName", room)
	}
}

// markRoomCleanupDone 在 room 已被 LiveKit 确认不存在（room_finished webhook / 对账确认缺失）时
// 直接落库清理完成，避免无意义的删除调用。
func (s *Service) markRoomCleanupDone(ctx context.Context, callID string, kind int16, room string) {
	if s.db == nil || callID == "" {
		return
	}
	now := time.Now().UnixMilli()
	s.enqueueRoomCleanup(callID, kind, room)
	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_room_cleanup
		   SET status = $2, cleaned_at = CASE WHEN cleaned_at = 0 THEN $3 ELSE cleaned_at END,
		       last_error = '', flagged_manual = false, updated_at = $3
		 WHERE call_id = $1 AND status <> $2`, callID, cleanupStatusCleaned, now); err != nil {
		log.ZWarn(ctx, "mark rtc room cleanup done failed", err, "callID", callID)
	}
	if kind == callKindGroup {
		if _, err := s.db.Pool.Exec(ctx, `UPDATE rtc_group_calls SET room_cleaned = true WHERE call_id = $1`, callID); err != nil {
			log.ZWarn(ctx, "mark group call room cleaned failed", err, "callID", callID)
		}
	}
}

// processRoomCleanup 尝试清理一条已登记的 Room，并维护重试次数、退避、人工标记与异常队列。
func (s *Service) processRoomCleanup(ctx context.Context, callID string) {
	if s.db == nil || callID == "" {
		return
	}
	var (
		kind       int16
		room       string
		status     int16
		attempts   int
		flagged    bool
		flagBefore bool
	)
	err := s.db.Pool.QueryRow(ctx, `
		SELECT call_kind, room_name, status, attempts, flagged_manual
		  FROM rtc_room_cleanup WHERE call_id = $1`, callID).Scan(&kind, &room, &status, &attempts, &flagged)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		log.ZWarn(ctx, "load rtc room cleanup item failed", err, "callID", callID)
		return
	}
	if status == cleanupStatusCleaned {
		return
	}
	flagBefore = flagged
	if attempts > 0 {
		prommetrics.RTCRoomCleanupRetryInc()
	}
	delErr := s.DeleteRoom(ctx, room)
	now := time.Now().UnixMilli()
	if delErr == nil || isLiveKitNotFound(delErr) {
		if _, err := s.db.Pool.Exec(ctx, `
			UPDATE rtc_room_cleanup
			   SET status = $2, cleaned_at = $3, last_error = '', flagged_manual = false, updated_at = $3
			 WHERE call_id = $1`, callID, cleanupStatusCleaned, now); err != nil {
			log.ZWarn(ctx, "mark rtc room cleanup success failed", err, "callID", callID, "roomName", room)
			return
		}
		if kind == callKindGroup {
			if _, err := s.db.Pool.Exec(ctx, `UPDATE rtc_group_calls SET room_cleaned = true WHERE call_id = $1`, callID); err != nil {
				log.ZWarn(ctx, "update group room_cleaned failed", err, "callID", callID)
			}
		}
		prommetrics.RTCRoomCleanupSuccessInc()
		log.ZInfo(ctx, "rtc room cleanup success", "callID", callID, "roomName", room,
			"cleanupStatus", "cleaned", "attempts", attempts+1)
		// 清理成功后自动消除相关未决异常。
		s.resolveAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""))
		s.resolveAnomaly(ctx, anomalyKey("cleanup_exhausted", room, ""))
		return
	}

	attempts++
	flagged = flagged || attempts >= s.roomCleanupEffectiveMaxAttempts()
	nextRetry := now + cleanupBackoffMS(attempts, s.cfg.Reconcile.EffectiveCleanupRetrySeconds())
	errText := delErr.Error()
	if len(errText) > 500 {
		errText = errText[:500]
	}
	if _, uerr := s.db.Pool.Exec(ctx, `
		UPDATE rtc_room_cleanup
		   SET attempts = $2, last_error = $3, next_retry_at = $4, flagged_manual = $5, updated_at = $6
		 WHERE call_id = $1`, callID, attempts, errText, nextRetry, flagged, now); uerr != nil {
		log.ZWarn(ctx, "update rtc room cleanup retry failed", uerr, "callID", callID)
	}
	if flagged && !flagBefore {
		// 重试耗尽：写入异常队列（人工处理队列）并告警；后台仍以封顶退避继续尝试删除。
		s.upsertAnomaly(ctx, anomalyKey("cleanup_exhausted", room, ""), "cleanup_exhausted", callID, kind, "", room,
			"room cleanup retries exhausted: "+errText, false)
		log.ZError(ctx, "rtc room cleanup retries exhausted, flagged for manual handling",
			delErr, "callID", callID, "roomName", room, "cleanupStatus", "exhausted",
			"attempts", attempts, "errorCode", "room_cleanup_failed")
	} else {
		log.ZWarn(ctx, "rtc room cleanup failed, will retry", delErr,
			"callID", callID, "roomName", room, "cleanupStatus", "retry_pending",
			"attempts", attempts, "errorCode", "room_cleanup_failed")
	}
	prommetrics.RTCRoomCleanupFailureInc()
}

// sweepRoomCleanup 周期扫描待清理/重试中的 Room。
// 多实例安全：通过 FOR UPDATE SKIP LOCKED 领取条目并写 30s 租约，同一行不会被两个实例同时处理；
// 即使租约过期后重复删除，LiveKit DeleteRoom 对不存在的 room 返回 not_found 也按幂等成功处理。
func (s *Service) sweepRoomCleanup(ctx context.Context) {
	if s.db == nil || s.cfg.LiveKitAPIKey == "" {
		return
	}
	// 回填：历史/异常情况下已终态但 room_cleaned=false 的群通话，确保进入统一清理队列。
	now := time.Now().UnixMilli()
	_, _ = s.db.Pool.Exec(ctx, `
		INSERT INTO rtc_room_cleanup (call_id, call_kind, room_name, status, created_at, updated_at)
		SELECT call_id, $1, room_name, $2, $3, $3
		  FROM rtc_group_calls
		 WHERE state = $4 AND room_cleaned = false AND end_time > 0
		ON CONFLICT (call_id) DO NOTHING`, callKindGroup, cleanupStatusPending, now, GroupCallStateEnded)

	const cleanupLeaseMS = int64(30_000)
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_room_cleanup
		   SET next_retry_at = $1 + $2, updated_at = $1
		 WHERE call_id IN (
			SELECT call_id FROM rtc_room_cleanup
			 WHERE status = $3 AND next_retry_at <= $1
			 ORDER BY created_at ASC
			 LIMIT 20
			 FOR UPDATE SKIP LOCKED
		 )
		 RETURNING call_id`, now, cleanupLeaseMS, cleanupStatusPending)
	if err != nil {
		log.ZWarn(ctx, "claim rtc room cleanup items failed", err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		s.processRoomCleanup(ctx, id)
	}
}