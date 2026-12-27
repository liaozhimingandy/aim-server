package accountnotify

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Store 是账号事件台账的最小契约（生产实现见 pkg/common/storage/database/pg）。
//
// Claim 必须是原子的「插入或已存在」语义：返回 true 表示本次调用获得该事件的投递权，
// 只有返回 true 的调用方才允许投递通知。这是幂等的最终防线，不依赖客户端去重。
// 实现可以（且应该）允许对 status = failed 的残留事件重新认领，以支持安全重试；
// 但对 pending / sent / skipped 必须拒绝，避免重复投递。
type Store interface {
	Claim(ctx context.Context, ev Event) (bool, error)
	MarkSent(ctx context.Context, eventID, clientMsgID, serverMsgID string) error
	MarkFailed(ctx context.Context, eventID, reason string) error
	MarkSkipped(ctx context.Context, eventID, reason string) error
	// Retryable 返回上次投递确定失败、且已冷却的事件，供后台重试扫描重新投递。
	Retryable(ctx context.Context, limit int) ([]Event, error)
}

// Sender 把一条已决策的通知投递为 AIM 团队会话里的一条正式 IM 消息。
// 返回的 clientMsgID 由实现生成，用于台账回溯（消息表里的幂等键）。
type Sender interface {
	SendAccountNotification(ctx context.Context, toUserID string, ev Event, plan Plan) (clientMsgID string, err error)
}

// Options 控制行为开关，便于测试与灰度。
type Options struct {
	// Disabled 为 true 时只写台账不投递（运维开关）。
	Disabled bool
	// Clock 可注入可控时钟。
	Clock func() time.Time
}

// Service 是账号事件通知服务。
type Service struct {
	store  Store
	sender Sender
	opt    Options
}

// New 构造通知服务；store / sender 任一为空时返回 nil，调用方据 nil 判断「功能未启用」。
func New(store Store, sender Sender, opt Options) *Service {
	if store == nil || sender == nil {
		return nil
	}
	if opt.Clock == nil {
		opt.Clock = time.Now
	}
	return &Service{store: store, sender: sender, opt: opt}
}

// nowFunc 供 BuildPlan 在没有显式时间时兜底（便于单测）。
var nowFunc = time.Now

// Handle 处理一条账号事件：校验 → 策略 → 幂等认领 → 渲染 → 投递 → 记账。
//
// 返回 nil 表示「已处理或按策略忽略」，不代表消息一定送达；
// 投递失败会返回错误，同时台账标记 failed，供后台重试扫描。
func (s *Service) Handle(ctx context.Context, ev Event) error {
	if s == nil {
		return nil
	}
	if !ev.Valid() {
		return errors.New("accountnotify: invalid event")
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = s.opt.Clock()
	}
	if !ShouldNotify(ev.Type) {
		return nil
	}
	claimed, err := s.store.Claim(ctx, ev)
	if err != nil {
		return err
	}
	if !claimed {
		// 已投递过：同一事件重复到达，直接忽略——这是幂等的关键路径。
		return nil
	}
	if s.opt.Disabled {
		return s.store.MarkSkipped(ctx, ev.EventID, "accountnotify disabled by config")
	}
	plan, ok := BuildPlan(ev)
	if !ok {
		return s.store.MarkSkipped(ctx, ev.EventID, "no plan for event type")
	}
	clientMsgID, sendErr := s.sender.SendAccountNotification(ctx, ev.UserID, ev, plan)
	if sendErr != nil {
		_ = s.store.MarkFailed(ctx, ev.EventID, sendErr.Error())
		return sendErr
	}
	return s.store.MarkSent(ctx, ev.EventID, clientMsgID, "")
}

// Retry 扫描并重投「上次确定失败」的事件。返回成功重投的条数。
//
// 只处理 status=failed：这类事件的消息确定没有落地，重投不会产生重复通知；
// pending / sent / skipped 不参与扫描（见 pg.AccountEventStore.Claim 的说明）。
func (s *Service) Retry(ctx context.Context, limit int) (int, error) {
	if s == nil || limit <= 0 {
		return 0, nil
	}
	events, err := s.store.Retryable(ctx, limit)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ev := range events {
		if err := s.Handle(ctx, ev); err == nil {
			n++
		}
	}
	return n, nil
}

// RunRetryLoop 周期重试，直到 ctx 结束。interval <= 0 时使用默认 2 分钟。
func (s *Service) RunRetryLoop(ctx context.Context, interval time.Duration) {
	if s == nil {
		return
	}
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			_, _ = s.Retry(ctx, 20)
		}
	}
}

// EventMetadata 把事件的可公开展示字段序列化为消息 Ex 字段，
// 供 SDK 解析成结构化通知模型（客户端不需要自己拼文案）。
func EventMetadata(ev Event, plan Plan) string {
	payload := map[string]any{
		"notification_id":  ev.EventID,
		"event_type":       string(ev.Type),
		"title":            plan.Title,
		"body":             plan.Body,
		"severity":         string(plan.RiskLevel),
		"action":           string(plan.Action),
		"metadata_version": 1,
		"occurred_at":      ev.OccurredAt.UnixMilli(),
		"source":           string(ev.Source),
	}
	if ev.DeviceType != "" || ev.DeviceName != "" {
		payload["device"] = map[string]string{
			"type": ev.DeviceType,
			"name": ev.DeviceName,
		}
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(buf)
}