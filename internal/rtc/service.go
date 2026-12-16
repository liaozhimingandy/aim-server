// Package rtc 实现 AIM 通话业务：通话状态以 PostgreSQL 为唯一权威源，
// 媒体面由 LiveKit 承担，服务端只负责状态机推进与短期 token 签发。
package rtc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/database/pg"
	"github.com/jackc/pgx/v5"
)

// CallState 是 AIM 业务通话状态，与 LiveKit 的媒体连接状态互不替代。
type CallState int16

const (
	StateInitiating CallState = 1 // 已创建，正在通知被叫
	StateRinging    CallState = 2 // 已振铃，等待被叫处理
	StateConnected  CallState = 3 // 已接听，允许建立媒体
	StateEnded      CallState = 4 // 正常结束
	StateRejected   CallState = 5 // 被叫拒绝
	StateCancelled  CallState = 6 // 主叫取消
	StateFailed     CallState = 7 // 超时 / 异常
)

const (
	CallTypeAudio int16 = 1
	CallTypeVideo int16 = 2
)

// ErrCallNotFound 等业务错误，HTTP 层映射为对应的 errCode。
var (
	ErrCallNotFound   = errors.New("call not found")
	ErrCallTerminated = errors.New("call already terminated")
	ErrNotParticipant = errors.New("caller is not a participant of this call")
	ErrNoPermission   = errors.New("no permission for this call action")
	ErrCallBusy       = errors.New("participant already has an active call")
	ErrStateConflict  = errors.New("call state conflict")
	ErrRTCDisabled    = errors.New("rtc disabled")
)

// Call 是一条通话记录。
type Call struct {
	CallID       string
	RoomName     string
	CallType     int16
	CallerID     string
	CalleeID     string
	CallerDevice string
	CalleeDevice string
	State        CallState
	EndReason    string
	CreateTime   int64
	UpdateTime   int64
	AnsweredTime int64
	EndTime      int64
}

func (c *Call) IsActive() bool {
	return c.State == StateInitiating || c.State == StateRinging || c.State == StateConnected
}

// Service 是通话业务服务。
type Service struct {
	db  *pg.DB
	cfg config.RTC

	mu      sync.Mutex
	sweeper bool
}

// New 创建服务并完成表结构迁移。
func New(ctx context.Context, pgCfg config.Postgres, rtcCfg config.RTC) (*Service, error) {
	if !rtcCfg.Enable {
		return &Service{cfg: rtcCfg}, nil
	}
	if pgCfg.Host == "" {
		return nil, fmt.Errorf("rtc: postgres config missing")
	}
	db, err := pg.Open(ctx, pgCfg)
	if err != nil {
		return nil, err
	}
	if pgCfg.MigrateOnStart {
		if err := db.Migrate(ctx); err != nil {
			return nil, err
		}
	}
	s := &Service{db: db, cfg: rtcCfg}
	return s, nil
}

// Start 启动振铃超时清理任务。
func (s *Service) Start(ctx context.Context) {
	if s.db == nil {
		return
	}
	s.mu.Lock()
	if s.sweeper {
		s.mu.Unlock()
		return
	}
	s.sweeper = true
	s.mu.Unlock()
	go s.sweepLoop(ctx)
}

func (s *Service) sweepLoop(ctx context.Context) {
	interval := 5 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			timeout := s.cfg.CallTimeoutSeconds
			if timeout <= 0 {
				timeout = 60
			}
			_ = s.FailExpired(ctx, int64(timeout)*1000)
		}
	}
}

// FailExpired 将超时未接听的振铃置为 failed。返回受影响条数。
func (s *Service) FailExpired(ctx context.Context, timeoutMS int64) error {
	if s.db == nil {
		return ErrRTCDisabled
	}
	now := time.Now().UnixMilli()
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_calls
		   SET state = $1, end_reason = 'timeout', update_time = $2, end_time = $2
		 WHERE state IN ($3, $4) AND create_time < $5`,
		StateFailed, now, StateInitiating, StateRinging, now-timeoutMS)
	return err
}

// StartCall 创建一次通话：call_id 与 room_name 都由服务端生成。
func (s *Service) StartCall(ctx context.Context, callerID, calleeID string, callType int16, callerDevice string) (*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callerID == "" || calleeID == "" {
		return nil, ErrNotParticipant
	}
	if callerID == calleeID {
		return nil, ErrCallBusy
	}
	if callType != CallTypeAudio && callType != CallTypeVideo {
		return nil, ErrStateConflict
	}
	callID, err := newCallID()
	if err != nil {
		return nil, err
	}
	roomName := s.roomName(callID)
	now := time.Now().UnixMilli()
	call := &Call{
		CallID:       callID,
		RoomName:     roomName,
		CallType:     callType,
		CallerID:     callerID,
		CalleeID:     calleeID,
		CallerDevice: callerDevice,
		State:        StateRinging,
		CreateTime:   now,
		UpdateTime:   now,
	}
	// 主叫和被叫都不允许同时处于两通未结束的通话里。
	if busy, err := s.hasActiveCall(ctx, callerID); err != nil {
		return nil, err
	} else if busy {
		return nil, ErrCallBusy
	}
	if busy, err := s.hasActiveCall(ctx, calleeID); err != nil {
		return nil, err
	} else if busy {
		return nil, ErrCallBusy
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO rtc_calls (call_id, room_name, call_type, caller_id, callee_id, caller_device,
		                       state, create_time, update_time)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)`,
		call.CallID, call.RoomName, call.CallType, call.CallerID, call.CalleeID,
		call.CallerDevice, call.State, call.CreateTime)
	if err != nil {
		return nil, err
	}
	return call, nil
}

func (s *Service) roomName(callID string) string {
	prefix := s.cfg.RoomPrefix
	if prefix == "" {
		prefix = "aim"
	}
	return prefix + "-" + callID
}

func (s *Service) hasActiveCall(ctx context.Context, userID string) (bool, error) {
	var count int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT count(1) FROM rtc_calls
		 WHERE state IN ($1,$2,$3) AND (caller_id = $4 OR callee_id = $4)`,
		StateInitiating, StateRinging, StateConnected, userID).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// GetCall 读取一条通话。
func (s *Service) GetCall(ctx context.Context, callID string) (*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	row := s.db.Pool.QueryRow(ctx, `
		SELECT call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device,
		       state, end_reason, create_time, update_time, answered_time, end_time
		  FROM rtc_calls WHERE call_id = $1`, callID)
	return scanCall(row)
}

// AcceptCall 被叫接听：ringing → connected。重复接听返回状态冲突，不会二次推进。
func (s *Service) AcceptCall(ctx context.Context, callID, userID, deviceID string) (*Call, error) {
	return s.transit(ctx, callID, userID, "accept", deviceID)
}

// RejectCall 被叫拒绝。
func (s *Service) RejectCall(ctx context.Context, callID, userID, reason string) (*Call, error) {
	return s.transit(ctx, callID, userID, "reject:"+reason, "")
}

// CancelCall 主叫取消。
func (s *Service) CancelCall(ctx context.Context, callID, userID string) (*Call, error) {
	return s.transit(ctx, callID, userID, "cancel", "")
}

// EndCall 任一方挂断已接听的通话。
func (s *Service) EndCall(ctx context.Context, callID, userID, reason string) (*Call, error) {
	return s.transit(ctx, callID, userID, "end:"+reason, "")
}

func (s *Service) transit(ctx context.Context, callID, userID, action, deviceID string) (*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	call, err := s.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	if userID != call.CallerID && userID != call.CalleeID {
		return nil, ErrNoPermission
	}
	now := time.Now().UnixMilli()
	var (
		newState   CallState
		endReason  string
		answeredAt int64
		calleeDev  string
	)
	switch {
	case action == "accept":
		if userID != call.CalleeID {
			return nil, ErrNoPermission
		}
		if call.State != StateRinging && call.State != StateInitiating {
			return nil, ErrStateConflict
		}
		newState = StateConnected
		answeredAt = now
		calleeDev = deviceID
	case action == "cancel":
		if userID != call.CallerID {
			return nil, ErrNoPermission
		}
		if call.State != StateRinging && call.State != StateInitiating {
			return nil, ErrStateConflict
		}
		newState = StateCancelled
		endReason = "caller_cancelled"
	case len(action) > 7 && action[:7] == "reject:":
		if userID != call.CalleeID {
			return nil, ErrNoPermission
		}
		if call.State != StateRinging && call.State != StateInitiating {
			return nil, ErrStateConflict
		}
		newState = StateRejected
		endReason = "callee_rejected"
		if r := action[7:]; r != "" {
			endReason = r
		}
	case len(action) > 4 && action[:4] == "end:":
		if !call.IsActive() {
			return nil, ErrCallTerminated
		}
		newState = StateEnded
		endReason = "hangup"
		if r := action[4:]; r != "" {
		endReason = r
		}
		answeredAt = call.AnsweredTime
	default:
		return nil, ErrStateConflict
	}

	// 用状态条件更新，避免并发下重复接听/重复挂断产生二次推进。
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_calls
		   SET state = CASE WHEN state IN ($1,$2,$3) THEN $4 ELSE state END,
		       answered_time = CASE WHEN $5::bigint > 0 THEN $5::bigint ELSE answered_time END,
		       callee_device = CASE WHEN $6 <> '' THEN $6 ELSE callee_device END,
		       end_reason = CASE WHEN state IN ($1,$2,$3) THEN $7 ELSE end_reason END,
		       end_time = CASE WHEN state IN ($1,$2,$3) THEN $8 ELSE end_time END,
		       update_time = $8
		 WHERE call_id = $9 AND state IN ($1,$2,$3)`,
		StateInitiating, StateRinging, StateConnected, newState, answeredAt,
		calleeDev, endReason, now, callID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// 已经被并发请求推进过，按最终状态回报。
		latest, getErr := s.GetCall(ctx, callID)
		if getErr != nil {
			return nil, getErr
		}
		if !latest.IsActive() {
			return nil, ErrStateConflict
		}
		return latest, nil
	}
	return s.GetCall(ctx, callID)
}

// ListIncoming 返回被叫待处理来电。
func (s *Service) ListIncoming(ctx context.Context, userID string) ([]*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device,
		       state, end_reason, create_time, update_time, answered_time, end_time
		  FROM rtc_calls
		 WHERE callee_id = $1 AND state IN ($2,$3)
		 ORDER BY create_time DESC LIMIT 20`,
		userID, StateInitiating, StateRinging)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Call
	for rows.Next() {
		c, err := scanCall(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func scanCall(row pgx.Row) (*Call, error) {
	var c Call
	err := row.Scan(&c.CallID, &c.RoomName, &c.CallType, &c.CallerID, &c.CalleeID,
		&c.CallerDevice, &c.CalleeDevice, &c.State, &c.EndReason,
		&c.CreateTime, &c.UpdateTime, &c.AnsweredTime, &c.EndTime)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCallNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func newCallID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
