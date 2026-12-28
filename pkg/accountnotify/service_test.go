package accountnotify

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeStore 用内存 map 模拟台账，Claim 的原子语义与生产 SQL 一致（主键冲突即已认领）。
type fakeStore struct {
	mu       sync.Mutex
	claimed  map[string]Event
	status   map[string]string
	failures map[string]string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		claimed:  map[string]Event{},
		status:   map[string]string{},
		failures: map[string]string{},
	}
}

// Claim 与生产 SQL 对齐：不存在则插入认领；已存在但 failed 时允许重新认领（安全重试）；
// pending / sent / skipped 一律拒绝。
func (f *fakeStore) Claim(_ context.Context, ev Event) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.claimed[ev.EventID]; ok {
		if f.status[ev.EventID] != "failed" {
			return false, nil
		}
		f.claimed[ev.EventID] = ev
		f.status[ev.EventID] = "pending"
		delete(f.failures, ev.EventID)
		return true, nil
	}
	f.claimed[ev.EventID] = ev
	f.status[ev.EventID] = "pending"
	return true, nil
}

func (f *fakeStore) MarkSent(_ context.Context, eventID, clientMsgID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[eventID] = "sent"
	return nil
}

func (f *fakeStore) MarkFailed(_ context.Context, eventID, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[eventID] = "failed"
	f.failures[eventID] = reason
	return nil
}

func (f *fakeStore) MarkSkipped(_ context.Context, eventID, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[eventID] = "skipped"
	f.failures[eventID] = reason
	return nil
}

func (f *fakeStore) Retryable(_ context.Context, limit int) ([]Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Event
	for id, ev := range f.claimed {
		if f.status[id] != "failed" {
			continue
		}
		out = append(out, ev)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

type fakeSender struct {
	mu     sync.Mutex
	sent   []Event
	plans  []Plan
	failBy map[string]error
}

func (f *fakeSender) SendAccountNotification(_ context.Context, _ string, ev Event, plan Plan) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.failBy[ev.EventID]; ok {
		return "", err
	}
	f.sent = append(f.sent, ev)
	f.plans = append(f.plans, plan)
	return "client-" + ev.EventID, nil
}

func newService(t *testing.T) (*Service, *fakeStore, *fakeSender) {
	t.Helper()
	store := newFakeStore()
	sender := &fakeSender{failBy: map[string]error{}}
	svc := New(store, sender, Options{Clock: func() time.Time { return time.Unix(1_800_000_000, 0) }})
	if svc == nil {
		t.Fatal("service should not be nil")
	}
	return svc, store, sender
}

func newDeviceEvent(userID, deviceID string) Event {
	return Event{
		EventID:    NewDeviceEventID(userID, deviceID),
		Type:       EventNewDeviceLogin,
		UserID:     userID,
		DeviceID:   deviceID,
		DeviceType: "ios",
		DeviceName: "iPhone 16",
		Source:     SourceAuthLogin,
	}
}

// 同一事件重复投递只能产生一条消息——幂等的核心回归用例。
func TestHandleIsIdempotent(t *testing.T) {
	svc, store, sender := newService(t)
	ev := newDeviceEvent("u_1", "dev-a")

	for i := 0; i < 3; i++ {
		if err := svc.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle #%d: %v", i, err)
		}
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	if store.status[ev.EventID] != "sent" {
		t.Fatalf("status = %q, want sent", store.status[ev.EventID])
	}
}

// 并发投递同一事件（多实例 / 账户中心重复回调）也只能成功一次。
func TestHandleConcurrentSameEvent(t *testing.T) {
	svc, _, sender := newService(t)
	ev := newDeviceEvent("u_2", "dev-b")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = svc.Handle(context.Background(), ev)
		}()
	}
	wg.Wait()
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
}

// 不同设备是不同事件，各自投递一条。
func TestHandleDifferentDevices(t *testing.T) {
	svc, _, sender := newService(t)
	_ = svc.Handle(context.Background(), newDeviceEvent("u_3", "dev-1"))
	_ = svc.Handle(context.Background(), newDeviceEvent("u_3", "dev-2"))
	if len(sender.sent) != 2 {
		t.Fatalf("sent = %d, want 2", len(sender.sent))
	}
}

// 常规登录 / Token 刷新 / WS 重连不在通知范围内，连台账都不应写。
func TestNonNotifiableEventsAreDropped(t *testing.T) {
	svc, store, sender := newService(t)
	ev := Event{EventID: "login-regular:u_4", Type: EventType("account.login_succeeded"), UserID: "u_4"}
	if err := svc.Handle(context.Background(), ev); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("sent = %d, want 0", len(sender.sent))
	}
	if len(store.claimed) != 0 {
		t.Fatalf("claimed = %d, want 0", len(store.claimed))
	}
}

// 投递失败要落 failed 供重试，但不能因此让事件变成「已投递」。
func TestHandleSendFailureMarksFailed(t *testing.T) {
	svc, store, sender := newService(t)
	ev := newDeviceEvent("u_5", "dev-c")
	sender.failBy[ev.EventID] = errors.New("msg rpc unavailable")

	if err := svc.Handle(context.Background(), ev); err == nil {
		t.Fatal("want error")
	}
	if store.status[ev.EventID] != "failed" {
		t.Fatalf("status = %q, want failed", store.status[ev.EventID])
	}

	// 重试（同一事件，台账仍是 failed，但 Claim 已占用 → 不会重复投递）
	delete(sender.failBy, ev.EventID)
	if err := svc.Handle(context.Background(), ev); err != nil {
		t.Fatalf("retry handle: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent after retry = %d, want 1", len(sender.sent))
	}
}

func TestBuildPlanWelcome(t *testing.T) {
	ev := Event{
		EventID:    RegisteredEventID("u_6"),
		Type:       EventRegistered,
		UserID:     "u_6",
		OccurredAt: time.Unix(1_800_000_000, 0),
		Metadata:   map[string]string{"user_name": "alice"},
	}
	plan, ok := BuildPlan(ev)
	if !ok {
		t.Fatal("want plan")
	}
	if plan.Title != "欢迎加入 AIM" {
		t.Fatalf("title = %q", plan.Title)
	}
	if !strings.Contains(plan.Body, "alice") {
		t.Fatalf("body should contain user_name, got %q", plan.Body)
	}
	if plan.Action != ActionAccountSecurity {
		t.Fatalf("action = %q", plan.Action)
	}
	if plan.RiskLevel != RiskInfo {
		t.Fatalf("risk = %q, want info", plan.RiskLevel)
	}
}

func TestBuildPlanNewDeviceContainsDeviceButNoSecret(t *testing.T) {
	ev := newDeviceEvent("u_7", "dev-d")
	ev.DeviceName = "Pixel 9"
	ev.Metadata = map[string]string{"ip": "1.2.3.4"} // 即使上游误传，也不能出现在正文
	plan, ok := BuildPlan(ev)
	if !ok {
		t.Fatal("want plan")
	}
	if !strings.Contains(plan.Body, "iOS") || !strings.Contains(plan.Body, "Pixel 9") {
		t.Fatalf("body missing device info: %q", plan.Body)
	}
	if strings.Contains(plan.Body, "1.2.3.4") {
		t.Fatalf("body must not leak ip: %q", plan.Body)
	}
	if plan.RiskLevel != RiskWarning {
		t.Fatalf("risk = %q, want warning", plan.RiskLevel)
	}
}

func TestBuildPlanSuspiciousIsCritical(t *testing.T) {
	plan, ok := BuildPlan(Event{EventID: "x", Type: EventSuspiciousLogin, UserID: "u_8"})
	if !ok {
		t.Fatal("want plan")
	}
	if plan.RiskLevel != RiskCritical {
		t.Fatalf("risk = %q, want critical", plan.RiskLevel)
	}
	if !strings.Contains(plan.Body, "异常登录") {
		t.Fatalf("body = %q", plan.Body)
	}
}

func TestEventMetadataJSON(t *testing.T) {
	ev := newDeviceEvent("u_9", "dev-e")
	plan, _ := BuildPlan(ev)
	raw := EventMetadata(ev, plan)
	for _, want := range []string{`"event_type":"account.new_device_login"`, `"severity":"warning"`, `"metadata_version":1`, `"notification_id":"account.new_device_login:u_9:dev-e"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("metadata missing %s: %s", want, raw)
		}
	}
}

func TestDisabledStillRecordsLedger(t *testing.T) {
	store := newFakeStore()
	sender := &fakeSender{failBy: map[string]error{}}
	svc := New(store, sender, Options{Disabled: true})
	ev := newDeviceEvent("u_10", "dev-f")
	if err := svc.Handle(context.Background(), ev); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("sent = %d, want 0", len(sender.sent))
	}
	if store.status[ev.EventID] != "skipped" {
		t.Fatalf("status = %q, want skipped", store.status[ev.EventID])
	}
}

func TestInvalidEventRejected(t *testing.T) {
	svc, _, _ := newService(t)
	if err := svc.Handle(context.Background(), Event{Type: EventFirstLogin}); err == nil {
		t.Fatal("want error for empty event id / user id")
	}
}

func TestNilServiceIsSafe(t *testing.T) {
	var svc *Service
	if err := svc.Handle(context.Background(), newDeviceEvent("u_11", "dev-g")); err != nil {
		t.Fatalf("nil service should be no-op, got %v", err)
	}
}
// 用户主动重新登录每次都应收到「登录成功提醒」，同一次会话重放保持幂等。
func TestRegularLoginIsNotifiedPerSession(t *testing.T) {
	svc, _, sender := newService(t)
	for _, sessionID := range []string{"sess-1", "sess-2"} {
		ev := Event{
			EventID: LoginEventID("u_login", sessionID),
			Type:    EventLogin,
			UserID:  "u_login",
			Source:  SourceAuthLogin,
		}
		if err := svc.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %s: %v", sessionID, err)
		}
	}
	replay := Event{EventID: LoginEventID("u_login", "sess-1"), Type: EventLogin, UserID: "u_login"}
	_ = svc.Handle(context.Background(), replay)
	if len(sender.sent) != 2 {
		t.Fatalf("sent = %d, want 2", len(sender.sent))
	}
	if sender.plans[0].Title != "登录成功提醒" {
		t.Fatalf("title = %q", sender.plans[0].Title)
	}
}
