// Package rtc 实现 AIM 通话业务：通话状态以 PostgreSQL 为唯一权威源，
// 媒体面由 LiveKit 承担，服务端只负责状态机推进与短期 token 签发。
package rtc

import (
	"aim/aim-server/pkg/common/idgen"
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/database/pg"
	"github.com/aim-im/aim-tools/log"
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
	// ErrRTCBadURL 表示 RTC_LIVEKITURL 不是一个客户端可连接 ws/wss 地址（例如配成了 http://192.168.x.x:10005）。
	ErrRTCBadURL   = errors.New("rtc livekit url is not a connectable ws/wss address")
	ErrInvalidArgs = errors.New("invalid call arguments")
	// ErrDeviceUnauthorized 表示该 user 的该设备不是本通话绑定的授权设备。
	// 同一用户的其它设备不能凭 userID 冒充已接听设备加入通话。
	ErrDeviceUnauthorized = errors.New("device is not authorized for this call")
	// ErrCallForbidden 表示关系策略拒绝本次呼叫（任一方黑名单，或开启仅好友可呼）。
	ErrCallForbidden = errors.New("call forbidden by relation policy")
)

// RelationChecker 复用 AIM 现有好友与黑名单能力，不在 RTC 内复制一份关系数据。
// 两个 bool 的语义与 relation 协议的 isFriend/isBlack 一致：
// first 表示 userID 的名单里是否包含 targetID，second 表示反向是否包含。
type RelationChecker interface {
	IsFriend(ctx context.Context, userID, targetID string) (bool, bool, error)
	IsBlack(ctx context.Context, userID, targetID string) (bool, bool, error)
}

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

	relation RelationChecker
	notifier Notifier
	records  CallRecordWriter

	groupNotifier GroupNotifier

	mu      sync.Mutex
	sweeper bool
	// recordMu 串行化通话记录消息的派发，避免周期补扫与终态即时派发并发重复投递。
	recordMu sync.Mutex

	// webhookSem 限制 Webhook 并发处理数（容量来自配置 rtc.webhook.maxConcurrency）。
	webhookSem chan struct{}
	// reconMu 保护对账缺失轮次计数（仅 leader 实例内存持有，重启归零后重新累计）。
	reconMu      sync.Mutex
	reconMissing map[string]int
	// reconOwner 是对账租约持有者标识（进程级唯一），用于多实例选主。
	reconOwner string
}

// New 创建服务并完成表结构迁移。
func New(ctx context.Context, pgCfg config.Postgres, rtcCfg config.RTC) (*Service, error) {
	if !rtcCfg.Enable {
		return &Service{cfg: rtcCfg}, nil
	}
	// 人数上限配置强校验：负值或超过硬上限 9 直接拒绝启动，避免带着非法配置运行。
	if err := rtcCfg.Limits.Validate(); err != nil {
		return nil, fmt.Errorf("rtc: %w", err)
	}
	// 第五阶段：Webhook/对账配置校验（负值/越界拒绝启动）。
	if err := rtcCfg.ValidateLifecycle(); err != nil {
		return nil, fmt.Errorf("rtc: %w", err)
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
	host, _ := os.Hostname()
	owner := fmt.Sprintf("%s-%d-%d", host, os.Getpid(), time.Now().UnixNano())
	s := &Service{db: db, cfg: rtcCfg, reconMissing: make(map[string]int), reconOwner: owner}
	if rtcCfg.Webhook.Enabled {
		s.webhookSem = make(chan struct{}, rtcCfg.Webhook.EffectiveMaxConcurrency())
	}
	return s, nil
}

// SetRelationChecker 注入好友/黑名单校验能力。为 nil 时只做黑名单无数据可查的退化处理：
// 服务未装配关系客户端时不额外拦截，保持旧行为。
func (s *Service) SetRelationChecker(rc RelationChecker) { s.relation = rc }

// SetCallRecordWriter 注入 IM 消息写入能力。未注入时通话照常工作，只是不产生通话记录消息。
func (s *Service) SetCallRecordWriter(w CallRecordWriter) { s.records = w }

// checkCallPolicy 在创建通话前复用 IM 关系数据做授权：
//   - 任一方把对方拉黑 → 拒绝呼叫（双向都拦，避免被拉黑后仍能响铃骚扰）；
//   - RequireFriendForCall 打开时，双方都不是好友 → 拒绝；
//   - 未配置关系客户端时放行，并在日志侧由上层记录，避免静默改变现网行为。
func (s *Service) checkCallPolicy(ctx context.Context, callerID, calleeID string) error {
	if s.relation == nil {
		return nil
	}
	b1, b2, err := s.relation.IsBlack(ctx, callerID, calleeID)
	if err != nil {
		// 关系查询失败按拒绝处理：通话授权不能因依赖故障而默认放行。
		return err
	}
	if b1 || b2 {
		return ErrCallForbidden
	}
	if !s.cfg.RequireFriendForCall {
		return nil
	}
	f1, f2, err := s.relation.IsFriend(ctx, callerID, calleeID)
	if err != nil {
		return err
	}
	if !f1 && !f2 {
		return ErrCallForbidden
	}
	return nil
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
	// 启动即补一次未完成的通话记录，覆盖"上次进程在写消息前退出"的情况。
	go s.sweepCallRecords(ctx)
	// 启动即补处理上次进程退出遗留的 Webhook 积压事件与待清理 Room（status=0/重试中）。
	go func() {
		s.sweepWebhookEvents(ctx)
		s.sweepRoomCleanup(ctx)
		s.sweepGroupCallRecords(ctx)
	}()
	go s.sweepLoop(ctx)
	if s.cfg.Webhook.Enabled {
		log.ZInfo(ctx, "rtc livekit webhook enabled", "maxConcurrency", s.cfg.Webhook.EffectiveMaxConcurrency(),
			"maxBodyBytes", s.cfg.Webhook.EffectiveMaxBodyBytes(), "maxAttempts", s.cfg.Webhook.EffectiveMaxAttempts())
	}
	if s.cfg.Reconcile.Enabled {
		log.ZInfo(ctx, "rtc media reconcile loop enabled", "intervalSeconds", s.cfg.Reconcile.EffectiveIntervalSeconds(),
			"missingRounds", s.cfg.Reconcile.EffectiveMissingRounds(),
			"evidenceGraceSeconds", s.cfg.Reconcile.EffectiveEvidenceGraceSeconds(),
			"staleCallSeconds", s.cfg.Reconcile.EffectiveStaleCallSeconds())
		go s.reconcileLoop(ctx)
	}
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
			// 群通话自愈：断线宽限到期、邀请超时、群解散/退群同步、无人加入超时结束、
			// 以及终态 room 删除重试。
			s.sweepGroupCalls(ctx, int64(timeout)*1000)
			// 第五阶段：统一 Room 清理队列（重试/退避/人工标记）与 Webhook 事件重试。
			s.sweepGroupRoomCleanup(ctx)
			s.sweepWebhookEvents(ctx)
			// 每 5s 补扫未生成的通话记录消息：进程内发送失败、Kafka 生产失败、
			// 服务重启都会留下 msg_status=1 的行，由这里幂等重试。
			s.sweepCallRecords(ctx)
			s.sweepGroupCallRecords(ctx)
			// 原 cleanupOrphanRooms（按前缀盲删）已由 reconcileLoop 的主动对账替代：
			// 删除前必须核对 AIM 数据库记录与 LiveKit 实际状态，未知 Room 只入异常队列不删除。
		}
	}
}

// FailExpired 将超时未接听的振铃置为 failed，并回收对应 LiveKit room。
// 返回受影响条数。
func (s *Service) FailExpired(ctx context.Context, timeoutMS int64) error {
	if s.db == nil {
		return ErrRTCDisabled
	}
	now := time.Now().UnixMilli()
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_call
		   SET state = $1, end_reason = 'timeout', update_time = $2, end_time = $2,
		       msg_status = CASE WHEN msg_status = 0 THEN $6 ELSE msg_status END
		 WHERE state IN ($3, $4) AND create_time < $5
		 RETURNING call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device`,
		StateFailed, now, StateInitiating, StateRinging, now-timeoutMS, msgStatusPending)
	if err != nil {
		return err
	}
	defer rows.Close()
	var expired []*Call
	for rows.Next() {
		c := &Call{State: StateFailed, EndReason: "timeout", EndTime: now}
		if err := rows.Scan(&c.CallID, &c.RoomName, &c.CallType, &c.CallerID, &c.CalleeID, &c.CallerDevice, &c.CalleeDevice); err != nil {
			return err
		}
		expired = append(expired, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range expired {
		s.cleanupRoom(c.CallID, c.RoomName)
		s.emit(c, "call_failed", "timeout")
		// 超时也是终态：生成"未接听"通话记录消息。
		s.dispatchCallRecord(ctx, c)
	}
	return nil
}

// StartCall 创建一次通话：call_id 与 room_name 都由服务端生成。
func (s *Service) StartCall(ctx context.Context, callerID, calleeID string, callType int16, callerDevice string) (*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if callerID == "" || calleeID == "" {
		return nil, ErrInvalidArgs
	}
	if callerID == calleeID {
		// 自己打自己属于参数错误，不能报 "忙"，否则客户端会以为对方正在通话。
		return nil, ErrInvalidArgs
	}
	if callType != CallTypeAudio && callType != CallTypeVideo {
		return nil, ErrInvalidArgs
	}
	if callerDevice == "" {
		// 设备是通话参与者的授权凭据，没有设备就无法签发可验证的 token。
		return nil, ErrInvalidArgs
	}
	if err := s.checkCallPolicy(ctx, callerID, calleeID); err != nil {
		return nil, err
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
	// 先查后插存在竞态，必须用同一事务内的 advisory lock 串行化两个用户的判断+写入，
	// 否则并发 start_call 会各自查到「空闲」并双双插入成功。
	tx, txErr := s.db.Pool.Begin(ctx)
	if txErr != nil {
		return nil, txErr
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 按 userID 排序加锁，避免 A→B 与 B→A 同时发起时互相等待。
	users := []string{callerID, calleeID}
	sort.Strings(users)
	for _, userID := range users {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, userID); err != nil {
			return nil, err
		}
	}
	for _, userID := range users {
		var count int
		if err := tx.QueryRow(ctx, `
			SELECT count(1) FROM rtc_call
			 WHERE state IN ($1,$2,$3) AND (caller_id = $4 OR callee_id = $4)`,
			StateInitiating, StateRinging, StateConnected, userID).Scan(&count); err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, ErrCallBusy
		}
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO rtc_call (call_id, room_name, call_type, caller_id, callee_id, caller_device,
		                       state, create_time, update_time)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)`,
		call.CallID, call.RoomName, call.CallType, call.CallerID, call.CalleeID,
		call.CallerDevice, call.State, call.CreateTime); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.emitDirected(call, "incoming_call", "", []string{call.CalleeID})
	s.emitDirected(call, "outgoing_call", "", []string{call.CallerID})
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
		SELECT count(1) FROM rtc_call
		 WHERE state IN ($1,$2,$3) AND (caller_id = $4 OR callee_id = $4)`,
		StateInitiating, StateRinging, StateConnected, userID).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// rowQuerier 抽象 pgxpool.Pool 与 pgx.Tx 的 QueryRow，便于在同一套扫描逻辑里
// 既读连接池也读事务，避免事务内外出现两份 schema 解析。
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const callColumns = `call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device,
	state, end_reason, create_time, update_time, answered_time, end_time`

func getCallFrom(ctx context.Context, q rowQuerier, callID string) (*Call, error) {
	return scanCall(q.QueryRow(ctx, `SELECT `+callColumns+` FROM rtc_call WHERE call_id = $1`, callID))
}

// GetCall 读取一条通话。
func (s *Service) GetCall(ctx context.Context, callID string) (*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	return getCallFrom(ctx, s.db.Pool, callID)
}

// AcceptCall 被叫接听：在同一事务内完成「设备绑定 + 状态推进 + token 签发」。
// 先推进状态再签 token 会留下 accepted 但拿不到凭证的永久中间态；这里把签名放在
// 提交前，签名失败直接回滚，通话仍停在 ringing，可以重试。
// 同一设备重复接听是幂等操作：返回已接通的 call + 新签发的 token。
func (s *Service) AcceptCall(ctx context.Context, callID, userID, deviceID string) (*Call, *JoinToken, error) {
	if s.db == nil {
		return nil, nil, ErrRTCDisabled
	}
	if deviceID == "" {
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

	call, err := getCallFrom(ctx, tx, callID)
	if err != nil {
		return nil, nil, err
	}
	if userID != call.CallerID && userID != call.CalleeID {
		return nil, nil, ErrNoPermission
	}
	if userID != call.CalleeID {
		return nil, nil, ErrNoPermission
	}
	if !call.IsActive() {
		return nil, nil, ErrCallTerminated
	}

	// 幂等：同一设备重复接听，不再改状态，只补发一个绑定同一 identity 的 token。
	if call.State == StateConnected {
		if call.CalleeDevice != deviceID {
			return nil, nil, ErrDeviceUnauthorized
		}
		join, signErr := s.buildJoinToken(ctx, call, userID, deviceID)
		if signErr != nil {
			return nil, nil, signErr
		}
		return call, join, nil
	}
	if call.State != StateInitiating && call.State != StateRinging {
		return nil, nil, ErrInvalidArgs
	}

	now := time.Now().UnixMilli()
	tag, err := tx.Exec(ctx, `
		UPDATE rtc_call
		   SET state = $1, answered_time = $2, callee_device = $3, update_time = $2
		 WHERE call_id = $4 AND state = ANY($5::smallint[])`,
		StateConnected, now, deviceID, callID,
		allowedStates([]CallState{StateInitiating, StateRinging}))
	if err != nil {
		return nil, nil, err
	}
	if tag.RowsAffected() == 0 {
		// 并发下已被其它请求推进：回滚后按最终状态判断，避免把「别人已接听」当成成功。
		_ = tx.Rollback(ctx)
		latest, getErr := s.GetCall(ctx, callID)
		if getErr != nil {
			return nil, nil, getErr
		}
		if latest.State == StateConnected && latest.CalleeDevice == deviceID {
			join, signErr := s.buildJoinToken(ctx, latest, userID, deviceID)
			if signErr != nil {
				return nil, nil, signErr
			}
			return latest, join, nil
		}
		if latest.State == StateConnected {
			return nil, nil, ErrDeviceUnauthorized
		}
		if !latest.IsActive() {
			return nil, nil, ErrCallTerminated
		}
		return nil, nil, ErrStateConflict
	}

	accepted := *call
	accepted.State = StateConnected
	accepted.CalleeDevice = deviceID
	accepted.AnsweredTime = now
	accepted.UpdateTime = now

	// 关键顺序：先把 token 签出来，再提交状态。签名失败 → 事务回滚 → 仍是 ringing。
	join, err := s.buildJoinToken(ctx, &accepted, userID, deviceID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	s.emit(&accepted, "call_accepted", "")
	return &accepted, join, nil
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

// GetCallForUser 读取通话，并校验 userID 必须是主叫或被叫。
// 通话记录含双方 userID，不能对任意登录用户开放，否则知道 call_id 就能查看他人通话。
func (s *Service) GetCallForUser(ctx context.Context, callID, userID string) (*Call, error) {
	call, err := s.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	if userID != call.CallerID && userID != call.CalleeID {
		return nil, ErrNoPermission
	}
	return call, nil
}

// transitionPlan 是一次状态推进的纯计算结果：允许的源状态、目标状态与要落库的字段。
type transitionPlan struct {
	newState   CallState
	endReason  string
	answeredAt int64
	calleeDev  string
	allowed    []CallState
}

// planTransition 只做规则判断，不碰数据库，便于单测覆盖各种竞态与非法调用。
func planTransition(action string, call *Call, userID string, now int64) (*transitionPlan, error) {
	if !call.IsActive() {
		// 已结束/已拒绝/已取消/已超时的通话，任何动作都只能是「已结束」。
		return nil, ErrCallTerminated
	}
	switch {
	case action == "accept":
		if userID != call.CalleeID {
			return nil, ErrNoPermission
		}
		if call.State != StateInitiating && call.State != StateRinging {
			return nil, ErrStateConflict
		}
		return &transitionPlan{
			newState:   StateConnected,
			answeredAt: now,
			// calleeDev 由调用方在真正执行时填入。
			allowed: []CallState{StateInitiating, StateRinging},
		}, nil

	case action == "cancel":
		if userID != call.CallerID {
			return nil, ErrNoPermission
		}
		if call.State != StateInitiating && call.State != StateRinging {
			return nil, ErrStateConflict
		}
		return &transitionPlan{
			newState:  StateCancelled,
			endReason: "caller_cancelled",
			allowed:   []CallState{StateInitiating, StateRinging},
		}, nil

	case len(action) >= 7 && action[:7] == "reject:":
		if userID != call.CalleeID {
			return nil, ErrNoPermission
		}
		if call.State != StateInitiating && call.State != StateRinging {
			return nil, ErrStateConflict
		}
		reason := "callee_rejected"
		if r := action[7:]; r != "" {
			reason = r
		}
		return &transitionPlan{
			newState:  StateRejected,
			endReason: reason,
			allowed:   []CallState{StateInitiating, StateRinging},
		}, nil

	case len(action) >= 4 && action[:4] == "end:":
		// 任一方可挂断进行中的通话，包括主叫在振铃阶段直接结束。
		reason := "hangup"
		if r := action[4:]; r != "" {
			reason = r
		}
		return &transitionPlan{
			newState:  StateEnded,
			endReason: reason,
			allowed:   []CallState{StateInitiating, StateRinging, StateConnected},
		}, nil

	default:
		return nil, ErrStateConflict
	}
}

// allowedStates 转成 []int16，pgx 才能把自定义 CallState 切片编码进 smallint[]。
func allowedStates(states []CallState) []int16 {
	out := make([]int16, 0, len(states))
	for _, st := range states {
		out = append(out, int16(st))
	}
	return out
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
	if !call.IsActive() {
		// 已终结的通话再次收到动作：顺手补一次 room 回收，然后返回 terminated。
		s.cleanupRoom(call.CallID, call.RoomName)
		return nil, ErrCallTerminated
	}
	now := time.Now().UnixMilli()
	plan, err := planTransition(action, call, userID, now)
	if err != nil {
		return nil, err
	}
	if action == "accept" {
		plan.calleeDev = deviceID
	}

	// 关键：WHERE 里只允许该动作合法的源状态。
	// 之前统一用 (initiating, ringing, connected)，会让「取消/拒绝」在
	// 被叫恰好接听的瞬间把已 connected 的通话改成 cancelled，媒体还在但业务已结束。
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_call
		   SET state = $1,
		       end_reason = $2,
		       answered_time = CASE WHEN $3::bigint > 0 THEN $3::bigint ELSE answered_time END,
		       callee_device = CASE WHEN $4 <> '' THEN $4 ELSE callee_device END,
		       end_time = CASE WHEN $2 <> '' THEN $5 ELSE end_time END,
		       msg_status = CASE WHEN $8::smallint > 0 AND msg_status = 0 THEN $8::smallint ELSE msg_status END,
		       update_time = $5
		 WHERE call_id = $6 AND state = ANY($7::smallint[])`,
		plan.newState, plan.endReason, plan.answeredAt, plan.calleeDev, now, callID,
		allowedStates(plan.allowed), terminalMsgStatus(plan.newState))
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// 已被并发请求推进过：按最终状态回报，已结束统一返回 terminated。
		latest, getErr := s.GetCall(ctx, callID)
		if getErr != nil {
			return nil, getErr
		}
		if !latest.IsActive() {
			return nil, ErrCallTerminated
		}
		return nil, ErrStateConflict
	}
	latest, err := s.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	if !latest.IsActive() {
		// 业务终态后立即回收 room：已加入的 participant 会被 LiveKit 断开。
		s.cleanupRoom(latest.CallID, latest.RoomName)
		s.emitTerminal(latest)
		// 通话记录消息：终态提交后异步写入 IM 消息体系，失败由补扫兜底。
		s.dispatchCallRecordAsync(ctx, latest.CallID)
	}
	return latest, nil
}

// terminalMsgStatus 返回本次状态推进应写入的 msg_status：
// 只有进入终态的动作才把通话标记为"待生成"，非终态推进返回 0（SQL 里保持原值）。
func terminalMsgStatus(state CallState) int16 {
	switch state {
	case StateEnded, StateRejected, StateCancelled, StateFailed:
		return msgStatusPending
	default:
		return msgStatusNone
	}
}

// emitTerminal 把终态映射成对外事件名。重复动作不会重复推送事件。
func (s *Service) emitTerminal(call *Call) {
	switch call.State {
	case StateRejected:
		s.emit(call, "call_rejected", call.EndReason)
	case StateCancelled:
		s.emit(call, "call_cancelled", call.EndReason)
	case StateEnded:
		s.emit(call, "call_ended", call.EndReason)
	case StateFailed:
		s.emit(call, "call_failed", call.EndReason)
	}
}

// ListIncoming 返回被叫待处理来电。
func (s *Service) ListIncoming(ctx context.Context, userID string) ([]*Call, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT call_id, room_name, call_type, caller_id, callee_id, caller_device, callee_device,
		       state, end_reason, create_time, update_time, answered_time, end_time
		  FROM rtc_call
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

// newCallID 生成通话主键。AIM ID Standard 1.0：统一 UUIDv7（32 位小写十六进制）。
// 旧实现只有 64 位随机、不携带时间信息；通话记录既需要时间有序也需要不可预测。
func newCallID() (string, error) {
	return idgen.New(), nil
}
