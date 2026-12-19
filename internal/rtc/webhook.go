package rtc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"aim/aim-server/pkg/common/prommetrics"
	"github.com/aim-im/aim-tools/log"
	"github.com/golang-jwt/jwt/v4"
	"github.com/jackc/pgx/v5"
)

// Webhook 事件处理状态（rtc_webhook_events.status）。
const (
	webhookStatusPending int16 = 0 // 已接收，待处理（handler 崩溃/重启后由 sweeper 接管）
	webhookStatusDone    int16 = 1 // 已处理（含业务幂等忽略）
	webhookStatusFailed  int16 = 2 // 处理失败，等待退避重试
	webhookStatusDead    int16 = 4 // 重试耗尽，进入死信（异常队列）
)

// webhookHandlerLeaseMS 是 handler 处理期间占用的租约：避免 sweeper 与正在同步处理的请求并发重复应用同一事件。
const webhookHandlerLeaseMS = int64(10_000)

var (
	ErrWebhookDisabled       = errors.New("rtc webhook disabled")
	ErrWebhookUnauthorized   = errors.New("rtc webhook unauthorized")
	ErrWebhookInvalidPayload = errors.New("rtc webhook invalid payload")

	errWebhookMissingHeader = errors.New("webhook auth header missing")
	errWebhookSecretMissing = errors.New("webhook livekit secret not configured")
	errWebhookTokenInvalid  = errors.New("webhook jwt invalid")
	errWebhookIssuer        = errors.New("webhook jwt issuer mismatch")
	errWebhookExpired       = errors.New("webhook jwt expired")
	errWebhookBodyHash      = errors.New("webhook body sha256 mismatch")
)

// livekitWebhookClaims 对应 LiveKit protocol 的 Webhook JWT claims：
// RegisteredClaims(iss/exp/nbf/sub) + sha256(base64(请求体哈希))。
// 与 github.com/livekit/protocol/webhook.verifier 的校验语义保持一致（HS256 + iss + exp + 请求体哈希）。
type livekitWebhookClaims struct {
	jwt.RegisteredClaims
	Sha256 string `json:"sha256"`
}

// webhookInt64 兼容 LiveKit protojson 对 int64 字段的编码（十进制字符串）与普通 JSON 数字。
// LiveKit v1.14 实际投递的 createdAt 为字符串，例如 "1797364954"。
type webhookInt64 int64

func (w *webhookInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*w = 0
		return nil
	}
	s = strings.Trim(s, `"`)
	if s == "" {
		*w = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*w = webhookInt64(v)
	return nil
}

// livekitWebhookEvent 是 LiveKit WebhookEvent 的最小解析视图（protojson 输出 camelCase）。
// 未覆盖字段（roomEndReason / track 详情等）直接忽略，不影响幂等与状态机判定。
type livekitWebhookEvent struct {
	Event       string       `json:"event"`
	ID          string       `json:"id"`
	CreatedAt   webhookInt64 `json:"createdAt"`
	NumDropped  webhookInt64 `json:"numDropped"`
	Room        *struct {
		Name string `json:"name"`
		Sid  string `json:"sid"`
	} `json:"room"`
	Participant *struct {
		Identity string `json:"identity"`
		Sid      string `json:"sid"`
		State    string `json:"state"`
	} `json:"participant"`
	Track *struct {
		Sid    string `json:"sid"`
		Type   string `json:"type"`
		Source string `json:"source"`
	} `json:"track"`
}

// WebhookResult 是 Webhook 处理的对外结果（仅用于日志/响应与测试断言）。
type WebhookResult struct {
	Status    string `json:"status"`
	EventID   string `json:"eventID,omitempty"`
	EventType string `json:"eventType,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	Duplicate bool   `json:"duplicate"`
}

// WebhookEnabled 返回 Webhook 是否启用。
func (s *Service) WebhookEnabled() bool {
	return s.db != nil && s.cfg.Enable && s.cfg.Webhook.Enabled
}

// WebhookMaxBodyBytes 返回请求体上限（字节）。
func (s *Service) WebhookMaxBodyBytes() int { return s.cfg.Webhook.EffectiveMaxBodyBytes() }

// WebhookTimeout 返回单次 Webhook 处理超时。
func (s *Service) WebhookTimeout() time.Duration {
	return time.Duration(s.cfg.Webhook.EffectiveTimeoutSeconds()) * time.Second
}

func relayError(err, target error) error {
	if err == nil {
		return nil
	}
	return target
}

func fingerprintHex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func parseLiveKitWebhook(body []byte) (*livekitWebhookEvent, error) {
	var ev livekitWebhookEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, err
	}
	if strings.TrimSpace(ev.Event) == "" {
		return nil, errors.New("webhook event missing")
	}
	ev.Event = strings.ToLower(strings.TrimSpace(ev.Event))
	return &ev, nil
}

// verifyLiveKitWebhook 使用 LiveKit 官方语义验证 Webhook：
//   - Authorization 头携带裸 JWT（也兼容 Bearer 前缀）；
//   - HS256 签名，密钥为 LiveKit API Secret（不落日志）；
//   - iss 必须等于 LiveKit API Key，exp/nbf 有效；
//   - JWT 内 sha256 声明必须等于 base64.StdEncoding(sha256(body))（常量时间比较）。
func (s *Service) verifyLiveKitWebhook(authHeader string, body []byte) error {
	tokenStr := strings.TrimSpace(authHeader)
	if tokenStr == "" {
		return errWebhookMissingHeader
	}
	if len(tokenStr) > 7 && strings.EqualFold(tokenStr[:7], "Bearer ") {
		tokenStr = strings.TrimSpace(tokenStr[7:])
	}
	if tokenStr == "" {
		return errWebhookMissingHeader
	}
	apiKey := s.cfg.LiveKitAPIKey
	secret := s.cfg.LiveKitAPISecret
	if apiKey == "" || secret == "" {
		return errWebhookSecretMissing
	}
	claims := &livekitWebhookClaims{}
	tok, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil || tok == nil || !tok.Valid {
		// 区分过期/无效仅用于指标标签，不向调用方暴露细节。
		if errors.Is(err, jwt.ErrTokenExpired) {
			return errWebhookExpired
		}
		return errWebhookTokenInvalid
	}
	if claims.Issuer != apiKey {
		return errWebhookIssuer
	}
	if claims.ExpiresAt == nil || !claims.ExpiresAt.Time.After(time.Now()) {
		return errWebhookExpired
	}
	sum := sha256.Sum256(body)
	expected := base64.StdEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(claims.Sha256), []byte(expected)) != 1 {
		return errWebhookBodyHash
	}
	return nil
}

func webhookRejectReason(err error) string {
	switch {
	case errors.Is(err, errWebhookMissingHeader):
		return "missing_header"
	case errors.Is(err, errWebhookTokenInvalid):
		return "invalid_signature"
	case errors.Is(err, errWebhookIssuer):
		return "issuer_mismatch"
	case errors.Is(err, errWebhookExpired):
		return "token_expired"
	case errors.Is(err, errWebhookBodyHash):
		return "body_hash_mismatch"
	case errors.Is(err, errWebhookSecretMissing):
		return "secret_missing"
	default:
		return "invalid"
	}
}

// HandleLiveKitWebhook 处理一次 LiveKit Webhook 请求：
// 1) 验签（失败 401，不落库不改状态）；2) 解析事件；3) 以 event_id（缺失时用请求体指纹）为唯一键
// 持久化；4) 同步尝试应用事件（失败则持久化重试状态，由后台 sweeper 重试）。
// 并发上限由 webhookSem 控制；任何分支都不打印 API Secret 与完整 JWT。
func (s *Service) HandleLiveKitWebhook(ctx context.Context, authHeader string, body []byte) (*WebhookResult, error) {
	if !s.WebhookEnabled() {
		return nil, ErrWebhookDisabled
	}
	if err := s.verifyLiveKitWebhook(authHeader, body); err != nil {
		reason := webhookRejectReason(err)
		prommetrics.RTCWebhookRejectedInc(reason)
		log.ZWarn(ctx, "rtc livekit webhook rejected", err, "errorCode", "webhook_"+reason, "eventType", "")
		return nil, ErrWebhookUnauthorized
	}
	if s.webhookSem != nil {
		select {
		case s.webhookSem <- struct{}{}:
			defer func() { <-s.webhookSem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ev, err := parseLiveKitWebhook(body)
	if err != nil {
		prommetrics.RTCWebhookRejectedInc("invalid_payload")
		log.ZWarn(ctx, "rtc livekit webhook invalid payload", err, "errorCode", "webhook_invalid_payload")
		return nil, ErrWebhookInvalidPayload
	}
	eventType := ev.Event
	prommetrics.RTCWebhookReceivedInc(eventType)

	eventID := strings.TrimSpace(ev.ID)
	fingerprint := fingerprintHex(body)
	if eventID == "" {
		// LiveKit v1.14 的 WebhookEvent.id 是 uuid；若未来版本/代理丢失 id，使用请求体哈希指纹兜底，
		// 边界：完全相同的请求体视为同一事件（重复投递可去重；内容不同则指纹不同）。
		eventID = "fp_" + fingerprint
	}
	room := ""
	if ev.Room != nil {
		room = ev.Room.Name
	}
	kind, callID, _ := s.parseRoomName(room)
	identity := ""
	if ev.Participant != nil {
		identity = ev.Participant.Identity
	}
	now := time.Now().UnixMilli()
	evTime := int64(ev.CreatedAt) * 1000
	if evTime <= 0 {
		evTime = now
	}

	var rowID int64
	err = s.db.Pool.QueryRow(ctx, `
		INSERT INTO rtc_webhook_events
			(event_id, fingerprint, event_type, event_time, room_name, call_id, call_kind, participant_id,
			 payload, status, next_retry_at, received_at, update_time)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)
		ON CONFLICT (event_id) DO NOTHING
		RETURNING id`,
		eventID, fingerprint, eventType, evTime, room, callID, kind, identity,
		string(body), webhookStatusPending, now+webhookHandlerLeaseMS, now).Scan(&rowID)
	if errors.Is(err, pgx.ErrNoRows) {
		prommetrics.RTCWebhookDuplicateInc()
		log.ZInfo(ctx, "rtc livekit webhook duplicate ignored", "webhookEventID", eventID, "eventType", eventType,
			"callID", callID, "roomName", room, "participantIdentity", identity)
		return &WebhookResult{Status: "duplicate", Duplicate: true, EventID: eventID, EventType: eventType}, nil
	}
	if err != nil {
		log.ZWarn(ctx, "rtc livekit webhook persist failed", err, "webhookEventID", eventID, "eventType", eventType,
			"callID", callID, "roomName", room, "errorCode", "webhook_persist_failed")
		return nil, err
	}

	outcome, procErr := s.applyWebhookEvent(ctx, ev, eventID, evTime)
	if procErr == nil {
		if _, uerr := s.db.Pool.Exec(ctx, `
			UPDATE rtc_webhook_events SET status = $2, outcome = $3, processed_at = $4, update_time = $4
			 WHERE id = $1`, rowID, webhookStatusDone, outcome, now); uerr != nil {
			log.ZWarn(ctx, "rtc livekit webhook mark processed failed", uerr,
				"webhookEventID", eventID, "eventType", eventType, "callID", callID, "outcome", outcome)
		}
		log.ZInfo(ctx, "rtc livekit webhook processed", "webhookEventID", eventID, "eventType", eventType,
			"callID", callID, "roomName", room, "participantIdentity", identity, "outcome", outcome)
		return &WebhookResult{Status: "processed", EventID: eventID, EventType: eventType, Outcome: outcome}, nil
	}
	s.markWebhookFailure(ctx, rowID, eventID, eventType, room, callID, kind, 1, procErr)
	return &WebhookResult{Status: "retry_pending", EventID: eventID, EventType: eventType}, nil
}

// markWebhookFailure 记录一次事件处理失败：未超上限则置 status=2 并指数退避；
// 达到 maxAttempts 置 status=4（死信）并写入异常队列告警。
func (s *Service) markWebhookFailure(ctx context.Context, rowID int64, eventID, eventType, room, callID string, kind int16, attempts int, procErr error) {
	now := time.Now().UnixMilli()
	maxAttempts := s.cfg.Webhook.EffectiveMaxAttempts()
	errText := ""
	if procErr != nil {
		errText = procErr.Error()
	}
	if len(errText) > 500 {
		errText = errText[:500]
	}
	prommetrics.RTCWebhookFailedInc()
	if attempts >= maxAttempts {
		if _, err := s.db.Pool.Exec(ctx, `
			UPDATE rtc_webhook_events
			   SET status = $2, outcome = 'dead_letter', attempts = $3, last_error = $4, update_time = $5
			 WHERE id = $1`, rowID, webhookStatusDead, attempts, errText, now); err != nil {
			log.ZWarn(ctx, "mark webhook dead failed", err, "webhookEventID", eventID)
		}
		prommetrics.RTCWebhookDeadInc()
		s.upsertAnomaly(ctx, anomalyKey("webhook_dead_letter", room, eventID), "webhook_dead_letter", callID, kind, "", room,
			"webhook event "+eventID+" ("+eventType+") failed after retries: "+errText, false)
		log.ZError(ctx, "rtc livekit webhook event dead-lettered", procErr,
			"webhookEventID", eventID, "eventType", eventType, "callID", callID, "roomName", room,
			"attempts", attempts, "errorCode", "webhook_process_failed")
		return
	}
	nextRetry := now + cleanupBackoffMS(attempts, s.cfg.Webhook.EffectiveRetryBackoffSeconds())
	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE rtc_webhook_events
		   SET status = $2, attempts = $3, last_error = $4, next_retry_at = $5, update_time = $6
		 WHERE id = $1 AND status <> $7`, rowID, webhookStatusFailed, attempts, errText, nextRetry, now, webhookStatusDone); err != nil {
		log.ZWarn(ctx, "mark webhook retry pending failed", err, "webhookEventID", eventID)
	}
	log.ZWarn(ctx, "rtc livekit webhook process failed, will retry", procErr,
		"webhookEventID", eventID, "eventType", eventType, "callID", callID, "roomName", room,
		"attempts", attempts, "errorCode", "webhook_process_failed")
}

// sweepWebhookEvents 领取并重试待处理/失败事件（多实例安全：FOR UPDATE SKIP LOCKED + 30s 租约）。
// 覆盖：处理失败退避重试、服务重启时 status=0/2 的积压事件、handler 处理中崩溃的遗留行。
func (s *Service) sweepWebhookEvents(ctx context.Context) {
	if s.db == nil {
		return
	}
	now := time.Now().UnixMilli()
	const leaseMS = int64(30_000)
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE rtc_webhook_events
		   SET attempts = attempts + 1, next_retry_at = $1 + $2, update_time = $1
		 WHERE id IN (
			SELECT id FROM rtc_webhook_events
			 WHERE status IN ($3, $4) AND next_retry_at <= $1
			 ORDER BY id ASC
			 LIMIT 10
			 FOR UPDATE SKIP LOCKED
		 )
		 RETURNING id, event_id, event_type, event_time, room_name, call_id, call_kind, payload, attempts`,
		now, leaseMS, webhookStatusPending, webhookStatusFailed)
	if err != nil {
		log.ZWarn(ctx, "claim rtc webhook events failed", err)
		return
	}
	type pendingWebhook struct {
		id        int64
		eventID   string
		eventType string
		eventTime int64
		room      string
		callID    string
		kind      int16
		payload   string
		attempts  int
	}
	var list []pendingWebhook
	for rows.Next() {
		var p pendingWebhook
		if err := rows.Scan(&p.id, &p.eventID, &p.eventType, &p.eventTime, &p.room, &p.callID, &p.kind, &p.payload, &p.attempts); err != nil {
			rows.Close()
			log.ZWarn(ctx, "scan pending webhook event failed", err)
			return
		}
		list = append(list, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.ZWarn(ctx, "iterate pending webhook events failed", err)
		return
	}
	for _, p := range list {
		ev, perr := parseLiveKitWebhook([]byte(p.payload))
		if perr != nil {
			s.markWebhookFailure(ctx, p.id, p.eventID, p.eventType, p.room, p.callID, p.kind, p.attempts, perr)
			continue
		}
		evTime := p.eventTime
		if evTime <= 0 {
			evTime = time.Now().UnixMilli()
		}
		outcome, procErr := s.applyWebhookEvent(ctx, ev, p.eventID, evTime)
		if procErr != nil {
			s.markWebhookFailure(ctx, p.id, p.eventID, p.eventType, p.room, p.callID, p.kind, p.attempts, procErr)
			continue
		}
		doneAt := time.Now().UnixMilli()
		if _, uerr := s.db.Pool.Exec(ctx, `
			UPDATE rtc_webhook_events
			   SET status = $2, outcome = $3, processed_at = $4, update_time = $4
			 WHERE id = $1`, p.id, webhookStatusDone, outcome, doneAt); uerr != nil {
			log.ZWarn(ctx, "mark retried webhook processed failed", uerr, "webhookEventID", p.eventID)
		}
		log.ZInfo(ctx, "rtc livekit webhook retried and processed", "webhookEventID", p.eventID, "eventType", p.eventType,
			"callID", p.callID, "roomName", p.room, "outcome", outcome, "attempts", p.attempts)
	}
}

// applyWebhookEvent 把已验签并持久化的事件应用到 AIM 业务状态。
// 所有状态变更都经过业务状态机条件更新（WHERE 源状态 + 媒体事件水位），绝不无条件覆盖终态。
// 返回值 outcome 记录处理结论，便于审计/测试断言；error 仅在数据库等基础设施失败时返回（触发重试）。
func (s *Service) applyWebhookEvent(ctx context.Context, ev *livekitWebhookEvent, eventID string, evTimeMS int64) (string, error) {
	room := ""
	if ev.Room != nil {
		room = ev.Room.Name
	}
	kind, callID, _ := s.parseRoomName(room)
	identity := ""
	if ev.Participant != nil {
		identity = ev.Participant.Identity
	}
	switch ev.Event {
	case "room_started":
		return s.handleRoomStarted(ctx, eventID, room, kind, callID)
	case "room_finished":
		return s.handleRoomFinished(ctx, eventID, room, kind, callID)
	case "participant_joined":
		return s.handleParticipantJoined(ctx, ev, eventID, room, kind, callID, identity, evTimeMS)
	case "participant_left":
		return s.handleParticipantLeft(ctx, ev, eventID, room, kind, callID, identity, evTimeMS)
	case "participant_connection_aborted":
		return s.handleParticipantLeft(ctx, ev, eventID, room, kind, callID, identity, evTimeMS)
	case "track_published", "track_unpublished":
		return s.handleTrackEvent(ctx, ev, room, kind, callID, identity)
	default:
		// 当前 LiveKit v1.14（protocol v1.54.1）不会产生 participant_connection_established /
		// participant_connection_failed 等事件；若上游未来发送未支持事件，持久化记录为 unsupported_event，
		// 不修改任何业务状态。
		log.ZWarn(ctx, "rtc livekit webhook unsupported event ignored", nil,
			"webhookEventID", eventID, "eventType", ev.Event, "callID", callID, "roomName", room, "outcome", "unsupported_event")
		return "unsupported_event", nil
	}
}

func (s *Service) handleRoomStarted(ctx context.Context, eventID, room string, kind int16, callID string) (string, error) {
	if kind == callKindUnknown {
		return "ignored_foreign_room", nil
	}
	switch kind {
	case callKindGroup:
		call, err := getGroupCallFrom(ctx, s.db.Pool, callID)
		if errors.Is(err, ErrGroupCallNotFound) || (err == nil && call.RoomName != room) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"room_started for room without AIM group call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		if !call.IsActive() {
			s.upsertAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""), "room_leaked_after_end", callID, kind, call.GroupID, room,
				"room_started after group call ended", false)
			s.enqueueAndProcessRoomCleanup(callID, callKindGroup, room)
			return "room_started_after_end", nil
		}
		log.ZInfo(ctx, "rtc media room registered", "webhookEventID", eventID, "eventType", "room_started",
			"callID", callID, "roomName", room, "outcome", "room_registered")
		return "room_registered", nil
	case callKindSingle:
		call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
		if errors.Is(err, ErrCallNotFound) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"room_started for room without AIM single call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		if !call.IsActive() {
			s.upsertAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""), "room_leaked_after_end", callID, kind, "", room,
				"room_started after single call ended", false)
			s.enqueueAndProcessRoomCleanup(callID, callKindSingle, room)
			return "room_started_after_end", nil
		}
		log.ZInfo(ctx, "rtc media room registered", "webhookEventID", eventID, "eventType", "room_started",
			"callID", callID, "roomName", room, "outcome", "room_registered")
		return "room_registered", nil
	}
	return "ignored_foreign_room", nil
}

func (s *Service) handleRoomFinished(ctx context.Context, eventID, room string, kind int16, callID string) (string, error) {
	if kind == callKindUnknown {
		return "ignored_foreign_room", nil
	}
	now := time.Now().UnixMilli()
	switch kind {
	case callKindGroup:
		call, err := getGroupCallFrom(ctx, s.db.Pool, callID)
		if errors.Is(err, ErrGroupCallNotFound) || (err == nil && call.RoomName != room) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"room_finished for room without AIM group call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		if call.IsActive() {
			if _, err := s.finalizeGroupCallFromMedia(ctx, call, "room_finished", 0); err != nil {
				return "", err
			}
			s.markRoomCleanupDone(ctx, callID, callKindGroup, room)
			s.resolveAnomaly(ctx, anomalyKey("room_missing", room, ""))
			return "group_call_ended_room_finished", nil
		}
		s.markRoomCleanupDone(ctx, callID, callKindGroup, room)
		s.resolveAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""))
		log.ZInfo(ctx, "rtc room finished confirmed cleanup", "webhookEventID", eventID, "eventType", "room_finished",
			"callID", callID, "roomName", room, "cleanupStatus", "cleaned", "outcome", "cleanup_confirmed")
		return "cleanup_confirmed", nil
	case callKindSingle:
		call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
		if errors.Is(err, ErrCallNotFound) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"room_finished for room without AIM single call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		if call.IsActive() {
			updated, err := s.finalizeSingleCallFromMedia(ctx, call, "room_finished")
			if err != nil {
				return "", err
			}
			s.markRoomCleanupDone(ctx, callID, callKindSingle, room)
			s.resolveAnomaly(ctx, anomalyKey("room_missing", room, ""))
			if updated != nil {
				s.emit(updated, "call_failed", "room_finished")
				s.dispatchCallRecordAsync(ctx, updated.CallID)
			}
			log.ZInfo(ctx, "rtc single call finalized by room_finished", "webhookEventID", eventID, "eventType", "room_finished",
				"callID", callID, "roomName", room, "cleanupStatus", "cleaned", "outcome", "single_call_failed_room_finished")
			return "single_call_failed_room_finished", nil
		}
		s.markRoomCleanupDone(ctx, callID, callKindSingle, room)
		s.resolveAnomaly(ctx, anomalyKey("room_leaked_after_end", room, ""))
		_ = now
		return "cleanup_confirmed", nil
	}
	return "ignored_foreign_room", nil
}

// finalizeGroupCallFromMedia 由媒体侧事件（room_finished / 对账 room_missing）把活跃群通话推进到终态。
// 使用条件更新 WHERE state=Active，保证与 EndGroupCall 等业务动作并发时只有一方生效、不会重复发消息。
// msgStatus 为 0 时自动按群是否已解散选择 PENDING / ABANDONED。
func (s *Service) finalizeGroupCallFromMedia(ctx context.Context, call *GroupCall, reason string, msgStatus int16) (bool, error) {
	if msgStatus == 0 {
		if gi, err := getGroupInfoFrom(ctx, s.db.Pool, call.GroupID); err == nil && (gi == nil || gi.IsDismissed()) {
			msgStatus = msgStatusAbandoned
		} else if err != nil {
			// 群信息读取失败不能当作已解散：保持 PENDING，由后续补扫或人工处理。
			msgStatus = msgStatusPending
		} else {
			msgStatus = msgStatusPending
		}
	}
	now := time.Now().UnixMilli()
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	res, err := tx.Exec(ctx, `UPDATE rtc_group_calls
		SET state = $1, end_time = $2, end_reason = $3, update_time = $2,
		    msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
		WHERE call_id = $5 AND state = $6`,
		GroupCallStateEnded, now, reason, msgStatus, call.CallID, GroupCallStateActive)
	if err != nil {
		return false, err
	}
	if res.RowsAffected() == 0 {
		return false, nil // 已被业务动作或其它事件终结
	}
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = $3, disconnect_deadline = 0, update_time = $2
		WHERE call_id = $4 AND join_state IN ($5, $6)`,
		GroupMemberLeft, now, reason, call.CallID, GroupMemberJoined, GroupMemberDisconnected); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE rtc_group_call_members
		SET join_state = $1, left_at = $2, end_reason = $3, disconnect_deadline = 0, update_time = $2
		WHERE call_id = $4 AND join_state IN ($5, $6, $7)`,
		GroupMemberTimeout, now, reason, call.CallID, GroupMemberInvited, GroupMemberRinging, GroupMemberAccepted); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	latest, err := s.GetGroupCall(ctx, call.CallID)
	if err != nil {
		return true, nil
	}
	s.emitGroupEvent(ctx, latest, groupEvent{eventType: GroupEventEnded, reason: reason, occupied: 0})
	if msgStatus == msgStatusPending {
		s.dispatchGroupCallRecordAsync(ctx, latest.CallID)
	}
	log.ZInfo(ctx, "rtc group call finalized by media event", "callID", latest.CallID, "groupID", latest.GroupID,
		"roomName", latest.RoomName, "endReason", reason, "msgStatus", msgStatus)
	return true, nil
}

// finalizeSingleCallFromMedia 由媒体侧事件把活跃单人通话推进到 StateFailed（reason=room_finished / room_missing）。
// 条件更新 WHERE state IN (active)，返回更新后的通话（未更新返回 nil）。
func (s *Service) finalizeSingleCallFromMedia(ctx context.Context, call *Call, reason string) (*Call, error) {
	now := time.Now().UnixMilli()
	updated, err := scanCall(s.db.Pool.QueryRow(ctx, `
		UPDATE rtc_calls
		   SET state = $1, end_reason = $2, end_time = $3, update_time = $3,
		       msg_status = CASE WHEN msg_status = 0 THEN $4 ELSE msg_status END
		 WHERE call_id = $5 AND state IN ($6, $7, $8)
		 RETURNING `+callColumns,
		StateFailed, reason, now, msgStatusPending, call.CallID, StateInitiating, StateRinging, StateConnected))
	if errors.Is(err, ErrCallNotFound) {
		return nil, nil // 已被并发终结
	}
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *Service) handleParticipantJoined(ctx context.Context, ev *livekitWebhookEvent, eventID, room string, kind int16, callID, identity string, evTime int64) (string, error) {
	if kind == callKindUnknown {
		return "ignored_foreign_room", nil
	}
	if identity == "" {
		return "ignored_empty_identity", nil
	}
	switch kind {
	case callKindGroup:
		call, err := getGroupCallFrom(ctx, s.db.Pool, callID)
		if errors.Is(err, ErrGroupCallNotFound) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"participant_joined for room without AIM group call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		m, err := getGroupMemberByIdentityFrom(ctx, s.db.Pool, callID, identity)
		if err != nil {
			return "", err
		}
		if m == nil || !call.IsActive() || !m.JoinState.OccupiesSlot() {
			detail := "participant_joined rejected: not an active member identity"
			switch {
			case m != nil && !call.IsActive():
				detail = "participant_joined rejected: group call already ended"
			case m != nil:
				detail = "participant_joined rejected: member state " + itoa(int(m.JoinState))
			}
			s.isolateParticipant(ctx, room, identity, callID, kind, call.GroupID, eventID, detail)
			return "rejected_unexpected_participant", nil
		}
		watermark, _, err := getMemberMediaWatermark(ctx, s.db.Pool, callID, m.UserID)
		if err != nil {
			return "", err
		}
		if evTime < watermark {
			log.ZInfo(ctx, "rtc participant_joined stale event ignored", "webhookEventID", eventID, "eventType", ev.Event,
				"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
				"participantIdentity", identity, "outcome", "stale_ignored")
			return "stale_ignored", nil
		}
		now := time.Now().UnixMilli()
		if m.JoinState == GroupMemberJoined {
			if _, err := s.db.Pool.Exec(ctx, `
				UPDATE rtc_group_call_members
				   SET last_media_event_time = GREATEST(last_media_event_time, $4),
				       last_media_event_id = CASE WHEN last_media_event_time <= $4 THEN $5 ELSE last_media_event_id END,
				       update_time = $6
				 WHERE call_id = $1 AND user_id = $2 AND participant_identity = $3 AND last_media_event_time <= $4`,
				callID, m.UserID, identity, evTime, eventID, now); err != nil {
				return "", err
			}
			return "noop_joined", nil
		}
		// 成员当前为 disconnected(9)：LiveKit 重连/宽限期内恢复。
		if m.DisconnectDeadline > 0 && m.DisconnectDeadline < now {
			// 宽限期已过：不通过媒体事件复活（名额可能已被释放，需客户端重新走 JoinGroupCall 原子占位）。
			return "stale_grace_expired", nil
		}
		tag, err := s.db.Pool.Exec(ctx, `
			UPDATE rtc_group_call_members
			   SET join_state = $4, disconnect_deadline = 0,
			       last_media_event_time = GREATEST(last_media_event_time, $5),
			       last_media_event_id = $6, update_time = $7
			 WHERE call_id = $1 AND user_id = $2 AND participant_identity = $3
			   AND join_state = $8 AND last_media_event_time <= $5`,
			callID, m.UserID, identity, GroupMemberJoined, evTime, eventID, now, GroupMemberDisconnected)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 0 {
			return "stale_or_changed", nil
		}
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventStateChanged, subjectUserID: m.UserID, deviceID: m.DeviceID,
			state: GroupMemberJoined, reason: "media_participant_joined", occupied: -1,
		})
		log.ZInfo(ctx, "rtc participant rejoined restored by webhook", "webhookEventID", eventID, "eventType", ev.Event,
			"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
			"participantIdentity", identity, "outcome", "applied_reconnected")
		return "applied_reconnected", nil
	case callKindSingle:
		call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
		if errors.Is(err, ErrCallNotFound) {
			s.upsertAnomaly(ctx, anomalyKey("unknown_room", room, ""), "unknown_room", callID, kind, "", room,
				"participant_joined for room without AIM single call record", false)
			return "unknown_room", nil
		}
		if err != nil {
			return "", err
		}
		if !singleCallAllowsIdentity(call, identity) {
			s.isolateParticipant(ctx, room, identity, callID, kind, "", eventID,
				"participant_joined rejected: identity does not match AIM call record")
			return "rejected_unexpected_participant", nil
		}
		return "observed", nil
	}
	return "ignored_foreign_room", nil
}

func (s *Service) handleParticipantLeft(ctx context.Context, ev *livekitWebhookEvent, eventID, room string, kind int16, callID, identity string, evTime int64) (string, error) {
	if kind == callKindUnknown {
		return "ignored_foreign_room", nil
	}
	if identity == "" {
		return "ignored_empty_identity", nil
	}
	switch kind {
	case callKindGroup:
		call, err := getGroupCallFrom(ctx, s.db.Pool, callID)
		if errors.Is(err, ErrGroupCallNotFound) {
			return "ignored_unknown_participant", nil
		}
		if err != nil {
			return "", err
		}
		if !call.IsActive() {
			return "ignored_call_ended", nil
		}
		m, err := getGroupMemberByIdentityFrom(ctx, s.db.Pool, callID, identity)
		if err != nil {
			return "", err
		}
		if m == nil {
			// 设备切换后旧 identity 的延迟事件，或已被移除成员迟到事件：不改成员状态。
			return "ignored_unknown_participant", nil
		}
		if m.JoinState != GroupMemberJoined && m.JoinState != GroupMemberDisconnected {
			return "ignored_member_not_joined", nil
		}
		watermark, _, err := getMemberMediaWatermark(ctx, s.db.Pool, callID, m.UserID)
		if err != nil {
			return "", err
		}
		if evTime < watermark {
			log.ZInfo(ctx, "rtc participant_left stale event ignored", "webhookEventID", eventID, "eventType", ev.Event,
				"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
				"participantIdentity", identity, "outcome", "stale_ignored")
			return "stale_ignored", nil
		}
		now := time.Now().UnixMilli()
		if m.JoinState == GroupMemberDisconnected {
			_, _ = s.db.Pool.Exec(ctx, `
				UPDATE rtc_group_call_members
				   SET last_media_event_time = GREATEST(last_media_event_time, $4),
				       last_media_event_id = CASE WHEN last_media_event_time <= $4 THEN $5 ELSE last_media_event_id END,
				       update_time = $6
				 WHERE call_id = $1 AND user_id = $2 AND participant_identity = $3 AND join_state = $7 AND last_media_event_time <= $4`,
				callID, m.UserID, identity, evTime, eventID, now, GroupMemberDisconnected)
			return "noop_disconnected", nil
		}
		deadline := now + s.cfg.DisconnectGraceMS()
		tag, err := s.db.Pool.Exec(ctx, `
			UPDATE rtc_group_call_members
			   SET join_state = $4, disconnect_deadline = $5,
			       last_media_event_time = GREATEST(last_media_event_time, $6),
			       last_media_event_id = $7, update_time = $8
			 WHERE call_id = $1 AND user_id = $2 AND participant_identity = $3
			   AND join_state = $9 AND last_media_event_time <= $6`,
			callID, m.UserID, identity, GroupMemberDisconnected, deadline, evTime, eventID, now, GroupMemberJoined)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 0 {
			return "stale_or_changed", nil
		}
		s.emitGroupEvent(ctx, call, groupEvent{
			eventType: GroupEventStateChanged, subjectUserID: m.UserID, deviceID: m.DeviceID,
			state: GroupMemberDisconnected, reason: ev.Event, occupied: -1,
		})
		prommetrics.RTCParticipantAbnormalDisconnectInc()
		log.ZInfo(ctx, "rtc participant marked disconnected by media event", "webhookEventID", eventID, "eventType", ev.Event,
			"callID", callID, "roomName", room, "userID", m.UserID, "deviceID", m.DeviceID,
			"participantIdentity", identity, "outcome", "marked_disconnected")
		return "marked_disconnected", nil
	case callKindSingle:
		call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
		if errors.Is(err, ErrCallNotFound) {
			return "ignored_unknown_participant", nil
		}
		if err != nil {
			return "", err
		}
		if !call.IsActive() {
			return "ignored_call_ended", nil
		}
		if !singleCallAllowsIdentity(call, identity) {
			return "ignored_unknown_participant", nil
		}
		// 单人通话：媒体断开不自动结束业务通话（可能只是网络闪断/重连），由客户端 SDK 或对账确认。
		return "observed", nil
	}
	return "ignored_foreign_room", nil
}

func (s *Service) handleTrackEvent(ctx context.Context, ev *livekitWebhookEvent, room string, kind int16, callID, identity string) (string, error) {
	if kind == callKindUnknown {
		return "ignored_foreign_room", nil
	}
	if kind == callKindGroup {
		m, err := getGroupMemberByIdentityFrom(ctx, s.db.Pool, callID, identity)
		if err != nil {
			return "", err
		}
		if m == nil || !m.JoinState.OccupiesSlot() {
			return "ignored_unknown_participant", nil
		}
		return "observed", nil
	}
	call, err := getSingleCallByRoomFrom(ctx, s.db.Pool, room)
	if errors.Is(err, ErrCallNotFound) {
		return "ignored_unknown_participant", nil
	}
	if err != nil {
		return "", err
	}
	if singleCallAllowsIdentity(call, identity) {
		return "observed", nil
	}
	return "ignored_unknown_participant", nil
}

// isolateParticipant 处理非法/越权 Participant：主动从 LiveKit 房间移除并写入异常队列
// （即使移除失败，下一轮对账也会再次识别并移除；绝不只更新数据库了事）。
func (s *Service) isolateParticipant(ctx context.Context, room, identity, callID string, kind int16, groupID, eventID, detail string) {
	rctx, cancel := context.WithTimeout(ctx, roomCleanupTimeout)
	err := s.RemoveParticipant(rctx, room, identity)
	cancel()
	if err != nil {
		log.ZWarn(ctx, "rtc isolate unexpected participant failed, reconcile will retry", err,
			"webhookEventID", eventID, "callID", callID, "roomName", room, "participantIdentity", identity,
			"errorCode", "isolate_participant_failed")
	}
	s.upsertAnomaly(ctx, anomalyKey("unexpected_participant", room, identity), "unexpected_participant", callID, kind, groupID, room, detail, true)
	prommetrics.RTCReconcileInconsistencyInc("unexpected_participant")
	log.ZWarn(ctx, "rtc unexpected participant rejected", err,
		"webhookEventID", eventID, "callID", callID, "roomName", room, "participantIdentity", identity,
		"outcome", "rejected_unexpected_participant")
}