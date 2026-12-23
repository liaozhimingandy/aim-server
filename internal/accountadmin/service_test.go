package accountadmin

import (
	"context"
	"errors"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

type fakeStore struct {
	acc          *model.UserAccount
	rec          *model.UserBanRecord
	changed      bool
	disableErr   error
	enableErr    error
	forceErr     error
	revokeErr    error
	revokedIDs   []string
	revokeCalls  int
	updateResult []string
	lastFail     string
	disableCalls int
	enableCalls  int
	forceCalls   int
}

func (f *fakeStore) GetAccountStatus(context.Context, string) (*model.UserAccount, error) {
	if f.acc == nil {
		return nil, model.ErrAccountNotFound
	}
	copy := *f.acc
	return &copy, nil
}
func (f *fakeStore) DisableUser(_ context.Context, p DisableParams) (*model.UserBanRecord, bool, error) {
	f.disableCalls++
	if f.disableErr != nil {
		return nil, false, f.disableErr
	}
	if f.rec == nil {
		f.rec = &model.UserBanRecord{ID: "r1", OperationID: "op1", UserID: p.UserID, OperationType: model.BanOperationDisable, BanType: p.BanType, ExpireAt: p.ExpireAt, Status: model.BanStatusActive, OperationResult: model.BanResultPending}
	}
	f.acc = &model.UserAccount{UserID: p.UserID, Status: model.AccountStatusDisabled, DisabledUntil: p.ExpireAt, Reason: p.Reason, DisabledBy: p.OperatorAdminID}
	return f.rec, f.changed, nil
}
func (f *fakeStore) EnableUser(context.Context, string, string, string, string, time.Time) (*model.UserBanRecord, bool, error) {
	f.enableCalls++
	if f.enableErr != nil {
		return nil, false, f.enableErr
	}
	f.acc = &model.UserAccount{Status: model.AccountStatusNormal}
	if f.rec == nil {
		f.rec = &model.UserBanRecord{ID: "r2", OperationID: "op2", OperationType: model.BanOperationEnable, Status: model.BanStatusCompleted, OperationResult: model.BanResultPending}
	}
	return f.rec, f.changed, nil
}
func (f *fakeStore) CreateAdminOperation(context.Context, string, string, string, string, string, string, time.Time) (*model.UserBanRecord, bool, error) {
	f.forceCalls++
	if f.forceErr != nil {
		return nil, false, f.forceErr
	}
	f.rec = &model.UserBanRecord{ID: "r3", OperationID: "op3", OperationType: model.BanOperationForceLogout, Status: model.BanStatusCompleted, OperationResult: model.BanResultPending}
	return f.rec, f.changed, nil
}
func (f *fakeStore) UpdateOperationResult(_ context.Context, _, result, failure string, _ time.Time) error {
	f.updateResult = append(f.updateResult, result)
	f.lastFail = failure
	return nil
}
func (f *fakeStore) ListBanRecords(context.Context, model.BanRecordFilter) (*model.BanRecordPage, error) {
	return &model.BanRecordPage{}, nil
}
func (f *fakeStore) RevokeAllUserSessions(context.Context, string, string, time.Time) ([]string, error) {
	f.revokeCalls++
	if f.revokeErr != nil {
		return nil, f.revokeErr
	}
	return f.revokedIDs, nil
}
func (f *fakeStore) ListUserSessions(context.Context, string, int, int) (int64, []*model.UserSessionView, error) {
	return 0, nil, nil
}
func (f *fakeStore) ExpireUserBans(context.Context, int, time.Time) ([]string, error) {
	return nil, nil
}

type fakeGuard struct {
	invalidated []*model.UserAccount
	err         error
}

func (g *fakeGuard) Invalidate(_ context.Context, _ string, acc *model.UserAccount) error {
	g.invalidated = append(g.invalidated, acc)
	return g.err
}

type fakeMarker struct {
	ids []string
	err error
}

func (m *fakeMarker) MarkRevoked(_ context.Context, ids []string, _ time.Duration) error {
	m.ids = append(m.ids, ids...)
	return m.err
}

type fakeLegacy struct{ calls int }

func (l *fakeLegacy) RevokeAllUserTokens(context.Context, string) error {
	l.calls++
	return nil
}

type fakeGateway struct {
	reason string
	err    error
	calls  int
}

func (g *fakeGateway) KickAllPlatforms(_ context.Context, _, reason string) error {
	g.calls++
	g.reason = reason
	return g.err
}

type fakeRTC struct {
	calls  int
	reason string
	err    error
}

func (r *fakeRTC) RemoveUserFromActiveCalls(_ context.Context, _, reason string) error {
	r.calls++
	r.reason = reason
	return r.err
}

func newTestService() (*Service, *fakeStore, *fakeGuard, *fakeMarker, *fakeLegacy, *fakeGateway, *fakeRTC) {
	st := &fakeStore{changed: true, revokedIDs: []string{"s1", "s2"}}
	g := &fakeGuard{}
	m := &fakeMarker{}
	l := &fakeLegacy{}
	gw := &fakeGateway{}
	rtc := &fakeRTC{}
	svc := New(Config{
		Store: st, Guard: g, SessionMarker: m, LegacyTokens: l,
		Gateway: gw, RTC: rtc, AdminIDs: []string{"admin1"}, AccessTokenTTL: time.Hour,
	})
	return svc, st, g, m, l, gw, rtc
}

func TestDisable_Permanent_Success(t *testing.T) {
	svc, st, g, m, l, gw, rtc := newTestService()
	svc.SetClock(func() time.Time { return time.Unix(1000, 0) })
	res, err := svc.Disable(context.Background(), "admin1", "u1", DisableRequest{
		Reason: "spam", BanType: model.BanTypePermanent, RequestID: "req1",
	})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if res.Result != model.BanResultSuccess || !res.Changed {
		t.Fatalf("unexpected result: %+v", res)
	}
	if st.disableCalls != 1 || st.revokeCalls != 1 {
		t.Fatalf("store calls disable=%d revoke=%d", st.disableCalls, st.revokeCalls)
	}
	if len(g.invalidated) != 1 || g.invalidated[0] == nil || g.invalidated[0].Status != model.AccountStatusDisabled {
		t.Fatalf("guard cache not refreshed with disabled state: %+v", g.invalidated)
	}
	if len(m.ids) != 2 {
		t.Fatalf("session ids not marked revoked: %v", m.ids)
	}
	if l.calls != 1 || gw.calls != 1 || gw.reason != "account_disabled" {
		t.Fatalf("legacy/gateway cleanup mismatch: legacy=%d gw=%d reason=%q", l.calls, gw.calls, gw.reason)
	}
	if rtc.calls != 1 || rtc.reason != "account_disabled" {
		t.Fatalf("rtc cleanup mismatch: %d %q", rtc.calls, rtc.reason)
	}
	if len(st.updateResult) == 0 || st.updateResult[len(st.updateResult)-1] != model.BanResultSuccess {
		t.Fatalf("audit result not recorded success: %v", st.updateResult)
	}
}

func TestDisable_Partial_WhenCleanupFails(t *testing.T) {
	svc, st, _, _, _, gw, _ := newTestService()
	gw.err = errors.New("gateway down")
	res, err := svc.Disable(context.Background(), "admin1", "u1", DisableRequest{
		Reason: "spam", BanType: model.BanTypePermanent, RequestID: "req1",
	})
	if err != nil {
		t.Fatalf("disable should succeed at DB layer: %v", err)
	}
	if res.Result != model.BanResultPartial {
		t.Fatalf("want partial, got %q failures=%v", res.Result, res.Failures)
	}
	if st.lastFail != "gateway_kick_failed" {
		t.Fatalf("failure not audited: %q", st.lastFail)
	}
}

func TestDisable_ValidationAndProtected(t *testing.T) {
	svc, st, _, _, _, _, _ := newTestService()
	cases := []struct {
		name    string
		adminID string
		target  string
		req     DisableRequest
		wantErr error
	}{
		{name: "missing reason", adminID: "admin1", target: "u1", req: DisableRequest{BanType: model.BanTypePermanent}, wantErr: ErrInvalidArgs},
		{name: "bad type", adminID: "admin1", target: "u1", req: DisableRequest{Reason: "x", BanType: "forever"}, wantErr: ErrInvalidArgs},
		{name: "permanent with expire", adminID: "admin1", target: "u1", req: DisableRequest{Reason: "x", BanType: model.BanTypePermanent, ExpireAt: ptrTime(time.Now().Add(time.Hour))}, wantErr: ErrInvalidArgs},
		{name: "temporary without expire", adminID: "admin1", target: "u1", req: DisableRequest{Reason: "x", BanType: model.BanTypeTemporary}, wantErr: ErrInvalidArgs},
		{name: "temporary expired", adminID: "admin1", target: "u1", req: DisableRequest{Reason: "x", BanType: model.BanTypeTemporary, ExpireAt: ptrTime(time.Now().Add(-time.Minute))}, wantErr: ErrInvalidArgs},
		{name: "protected admin", adminID: "adm2", target: "admin1", req: DisableRequest{Reason: "x", BanType: model.BanTypePermanent}, wantErr: ErrProtectedAccount},
		{name: "self disable", adminID: "adm2", target: "adm2", req: DisableRequest{Reason: "x", BanType: model.BanTypePermanent}, wantErr: ErrProtectedAccount},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Disable(context.Background(), tc.adminID, tc.target, tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
		})
	}
	if st.disableCalls != 0 {
		t.Fatalf("invalid requests must not reach store")
	}
}

func TestDisable_Temporary_SetsExpire(t *testing.T) {
	svc, st, _, _, _, _, _ := newTestService()
	now := time.Unix(1000, 0)
	svc.SetClock(func() time.Time { return now })
	exp := now.Add(2 * time.Hour)
	res, err := svc.Disable(context.Background(), "admin1", "u1", DisableRequest{
		Reason: "temp spam", BanType: model.BanTypeTemporary, ExpireAt: &exp, RequestID: "req2",
	})
	if err != nil || res.Result != model.BanResultSuccess {
		t.Fatalf("disable temp: res=%+v err=%v", res, err)
	}
	if res.Record == nil || res.Record.BanType != model.BanTypeTemporary || res.Record.ExpireAt == nil || !res.Record.ExpireAt.Equal(exp) {
		t.Fatalf("expire not persisted: %+v", res.Record)
	}
	if st.disableCalls != 1 {
		t.Fatalf("disable calls=%d", st.disableCalls)
	}
}

func TestEnable_InvalidatesGuardAndRecords(t *testing.T) {
	svc, st, g, _, _, gw, _ := newTestService()
	svc.SetClock(func() time.Time { return time.Unix(2000, 0) })
	res, err := svc.Enable(context.Background(), "admin1", "u1", "appeal approved", "req3")
	if err != nil || res.Result != model.BanResultSuccess {
		t.Fatalf("enable: res=%+v err=%v", res, err)
	}
	if st.enableCalls != 1 || len(st.updateResult) != 1 {
		t.Fatalf("enable calls=%d update=%v", st.enableCalls, st.updateResult)
	}
	if len(g.invalidated) != 1 || g.invalidated[0] != nil {
		t.Fatalf("enable must delete guard cache, got %+v", g.invalidated)
	}
	if gw.calls != 0 {
		t.Fatalf("enable must not kick active sessions (should already be revoked)")
	}
}

func TestForceLogout_DoesNotChangeStatus(t *testing.T) {
	svc, st, g, m, l, gw, rtc := newTestService()
	res, err := svc.ForceLogout(context.Background(), "admin1", "u1", "suspicious session", "req4")
	if err != nil || res.Result != model.BanResultSuccess {
		t.Fatalf("force logout: res=%+v err=%v", res, err)
	}
	if st.forceCalls != 1 || st.enableCalls != 0 || st.disableCalls != 0 {
		t.Fatalf("force logout must not change account status: %+v", st)
	}
	if len(g.invalidated) != 0 {
		t.Fatalf("force logout must not invalidate account guard")
	}
	if len(m.ids) != 2 || l.calls != 1 || gw.calls != 1 || gw.reason != "admin_force_logout" || rtc.calls != 1 {
		t.Fatalf("force logout cleanup mismatch: ids=%v legacy=%d gw=%d/%q rtc=%d", m.ids, l.calls, gw.calls, gw.reason, rtc.calls)
	}
}

func TestForceLogout_RequiresRequestID(t *testing.T) {
	svc, _, _, _, _, _, _ := newTestService()
	if _, err := svc.ForceLogout(context.Background(), "admin1", "u1", "r", ""); !errors.Is(err, ErrInvalidArgs) {
		t.Fatalf("expected invalid args, got %v", err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
