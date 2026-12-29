package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"aim/aim-server/pkg/auth/aimtoken"
	"aim/aim-server/pkg/auth/logto"
	"aim/aim-server/pkg/common/storage/model"
)

// fakeStore 是内存版存储，用于验证业务规则（不替代真实数据库集成测试）。
type fakeStore struct {
	mu         sync.Mutex
	users      map[string]string // accountID -> userID
	profiles   map[string][2]string
	settings   map[string]*model.UserSettings
	devices    map[string]*model.Device
	sessions   map[string]*model.AuthSession
	refresh    map[string]*model.RefreshToken // hash -> record
	refreshSeq int
	qrs        map[string]*model.QRLogin
	qrByTicket map[string]string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		users:      map[string]string{},
		profiles:   map[string][2]string{},
		settings:   map[string]*model.UserSettings{},
		devices:    map[string]*model.Device{},
		sessions:   map[string]*model.AuthSession{},
		refresh:    map[string]*model.RefreshToken{},
		qrs:        map[string]*model.QRLogin{},
		qrByTicket: map[string]string{},
	}
}

func (f *fakeStore) FindUserIDByAccountID(_ context.Context, accountID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.users[accountID]; ok {
		return id, nil
	}
	return "", model.ErrNotFound
}

func (f *fakeStore) BindAccountID(_ context.Context, userID, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[accountID] = userID
	return nil
}

func (f *fakeStore) CreateUserWithAccount(_ context.Context, userID, nickname, faceURL, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.users[accountID]; ok {
		return errors.New("duplicate account")
	}
	f.users[accountID] = userID
	f.profiles[userID] = [2]string{nickname, faceURL}
	return nil
}

func (f *fakeStore) UpdateUserProfile(_ context.Context, userID, nickname, faceURL string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profiles[userID] = [2]string{nickname, faceURL}
	return nil
}

func (f *fakeStore) TakeUser(_ context.Context, userID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[userID]
	if !ok {
		return "", "", model.ErrNotFound
	}
	return p[0], p[1], nil
}

func (f *fakeStore) TakeUserSettings(_ context.Context, userID string) (*model.UserSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, ok := f.settings[userID]
	if !ok {
		return &model.UserSettings{Version: 1, Values: map[string]any{}}, nil
	}
	cp := &model.UserSettings{Version: doc.Version, UpdatedAt: doc.UpdatedAt, Values: map[string]any{}}
	for k, v := range doc.Values {
		cp.Values[k] = v
	}
	return cp, nil
}

func (f *fakeStore) SaveUserSettings(_ context.Context, userID string, values map[string]any, updatedAt int64) (*model.UserSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := map[string]any{}
	for k, v := range values {
		cp[k] = v
	}
	doc := &model.UserSettings{Version: 1, UpdatedAt: updatedAt, Values: cp}
	f.settings[userID] = doc
	return doc, nil
}

func (f *fakeStore) UpsertDevice(_ context.Context, id string, d *model.Device) (*model.Device, *model.DeviceOwnershipChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if cur, ok := f.devices[d.DeviceID]; ok {
		var change *model.DeviceOwnershipChange
		if cur.UserID != d.UserID {
			prev := *cur
			change = &model.DeviceOwnershipChange{PreviousDevice: &prev}
			for sid, sess := range f.sessions {
				if sess.DeviceID == d.DeviceID && sess.UserID == prev.UserID && sess.Status == model.SessionStatusActive {
					sess.Status = model.SessionStatusRevoked
					sess.RevokedAt = &now
					sess.RevokeReason = "account_switched"
					change.RevokedSessionIDs = append(change.RevokedSessionIDs, sid)
				}
			}
			for _, rt := range f.refresh {
				if rt.DeviceID == d.DeviceID && rt.UserID == prev.UserID && rt.RevokedAt == nil {
					rt.RevokedAt = &now
					rt.RevokeReason = "account_switched"
				}
			}
			cur.UserID = d.UserID
			cur.FirstLoginAt = now
		}
		cur.DeviceType, cur.DeviceName, cur.Platform = d.DeviceType, d.DeviceName, d.Platform
		cur.OSVersion, cur.AppVersion, cur.Status = d.OSVersion, d.AppVersion, model.DeviceStatusActive
		cur.LastLoginAt, cur.LastActiveAt = now, now
		return cur, change, nil
	}
	dev := *d
	dev.ID = id
	dev.Status = model.DeviceStatusActive
	dev.FirstLoginAt, dev.LastLoginAt, dev.LastActiveAt = now, now, now
	f.devices[dev.DeviceID] = &dev
	return &dev, nil, nil
}

func (f *fakeStore) TakeDevice(_ context.Context, deviceID string) (*model.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		return d, nil
	}
	return nil, model.ErrNotFound
}

func (f *fakeStore) ListDevices(_ context.Context, userID string) ([]*model.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*model.Device
	for _, d := range f.devices {
		if d.UserID == userID {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out, nil
}

func (f *fakeStore) RevokeDevice(_ context.Context, userID, deviceID, reason string, now time.Time) (*model.Device, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devices[deviceID]
	if !ok || d.UserID != userID {
		return nil, nil, model.ErrNotFound
	}
	d.Status = model.DeviceStatusRevoked
	var ids []string
	for id, s := range f.sessions {
		if s.DeviceID == deviceID && s.Status == model.SessionStatusActive {
			s.Status = model.SessionStatusRevoked
			s.RevokedAt = &now
			s.RevokeReason = reason
			ids = append(ids, id)
		}
	}
	return d, ids, nil
}

func (f *fakeStore) TouchDevice(context.Context, string) error { return nil }

func (f *fakeStore) CreateSession(_ context.Context, v *model.AuthSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *v
	cp.Status = model.SessionStatusActive
	f.sessions[v.ID] = &cp
	return nil
}

func (f *fakeStore) TakeSession(_ context.Context, id string) (*model.AuthSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.sessions[id]; ok {
		return s, nil
	}
	return nil, model.ErrNotFound
}

func (f *fakeStore) MarkSessionRefreshed(_ context.Context, id string, expiresAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.sessions[id]; ok {
		now := time.Now()
		s.LastRefreshAt = &now
		s.ExpiresAt = expiresAt
	}
	return nil
}

func (f *fakeStore) RevokeSessions(_ context.Context, sessionIDs []string, reason string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range sessionIDs {
		if s, ok := f.sessions[id]; ok && s.Status == model.SessionStatusActive {
			s.Status = model.SessionStatusRevoked
			s.RevokedAt = &now
			s.RevokeReason = reason
		}
	}
	return nil
}

func (f *fakeStore) ActiveSessionIDsByDevice(_ context.Context, userID, deviceID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id, s := range f.sessions {
		if s.UserID == userID && s.DeviceID == deviceID && s.Status == model.SessionStatusActive {
			out = append(out, id)
		}
	}
	return out, nil
}

func (f *fakeStore) ActiveSessionIDsByUser(_ context.Context, userID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id, s := range f.sessions {
		if s.UserID == userID && s.Status == model.SessionStatusActive {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeStore) CreateRefreshToken(_ context.Context, v *model.RefreshToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *v
	f.refresh[v.TokenHash] = &cp
	return nil
}

func (f *fakeStore) ConsumeRefreshToken(_ context.Context, tokenHash, rotatedTo string) (*model.RefreshToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.refresh[tokenHash]
	if !ok {
		return nil, model.ErrNotFound
	}
	if rec.UsedAt != nil {
		return nil, model.ErrRefreshTokenReused
	}
	if rec.RevokedAt != nil || rec.ExpiresAt.Before(time.Now()) {
		return nil, model.ErrNotFound
	}
	now := time.Now()
	rec.UsedAt = &now
	rec.RotatedTo = rotatedTo
	return rec, nil
}

func (f *fakeStore) FindRefreshToken(_ context.Context, tokenHash string) (*model.RefreshToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.refresh[tokenHash]
	if !ok {
		return nil, model.ErrNotFound
	}
	cp := *rec
	return &cp, nil
}

func (f *fakeStore) SessionIDByTokenHash(_ context.Context, hash string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.refresh[hash]; ok {
		return rec.SessionID, nil
	}
	return "", model.ErrNotFound
}

func (f *fakeStore) CreateQRLogin(_ context.Context, v *model.QRLogin) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *v
	cp.Status = model.QRStatusWaiting
	f.qrs[v.QRLoginID] = &cp
	f.qrByTicket[v.Ticket] = v.QRLoginID
	return nil
}

func (f *fakeStore) TakeQRLogin(_ context.Context, id string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.qrs[id]; ok {
		return v, nil
	}
	return nil, model.ErrNotFound
}

func (f *fakeStore) TakeQRLoginByTicket(_ context.Context, ticket string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.qrByTicket[ticket]; ok {
		return f.qrs[id], nil
	}
	return nil, model.ErrNotFound
}

func (f *fakeStore) MarkQRScanned(_ context.Context, id, userID string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.qrs[id]
	if !ok || v.Status != model.QRStatusWaiting || v.ExpiresAt.Before(time.Now()) {
		return nil, model.ErrStateConflict
	}
	now := time.Now()
	v.Status = model.QRStatusScanned
	v.UserID = userID
	v.ScannedAt = &now
	return v, nil
}

func (f *fakeStore) MarkQRConfirmed(_ context.Context, id, userID string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.qrs[id]
	if !ok || v.Status != model.QRStatusScanned || v.UserID != userID {
		return nil, model.ErrStateConflict
	}
	now := time.Now()
	v.Status = model.QRStatusConfirmed
	v.ConfirmedAt = &now
	return v, nil
}

func (f *fakeStore) MarkQRRejected(_ context.Context, id, userID string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.qrs[id]
	if !ok || v.Status != model.QRStatusScanned || v.UserID != userID {
		return nil, model.ErrStateConflict
	}
	now := time.Now()
	v.Status = model.QRStatusRejected
	v.RejectedAt = &now
	return v, nil
}

func (f *fakeStore) MarkQRCancelled(_ context.Context, id string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.qrs[id]
	if !ok || (v.Status != model.QRStatusWaiting && v.Status != model.QRStatusScanned) {
		return nil, model.ErrStateConflict
	}
	now := time.Now()
	v.Status = model.QRStatusCancelled
	v.CancelledAt = &now
	return v, nil
}

func (f *fakeStore) ClaimQRLogin(_ context.Context, id, sessionID string) (*model.QRLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.qrs[id]
	if !ok || v.Status != model.QRStatusConfirmed || v.ClaimedAt != nil {
		return nil, model.ErrStateConflict
	}
	now := time.Now()
	v.Status = model.QRStatusCompleted
	v.CompletedAt = &now
	v.ClaimedAt = &now
	v.SessionID = sessionID
	return v, nil
}

// fakeRevocations 记录被撤销的会话。
type fakeRevocations struct {
	mu   sync.Mutex
	ids  map[string]bool
	errs bool
}

func newFakeRevocations() *fakeRevocations { return &fakeRevocations{ids: map[string]bool{}} }

func (f *fakeRevocations) MarkRevoked(_ context.Context, sessionIDs []string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errs {
		return errors.New("redis down")
	}
	for _, id := range sessionIDs {
		f.ids[id] = true
	}
	return nil
}

func (f *fakeRevocations) IsRevoked(_ context.Context, sessionID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errs {
		return false, errors.New("redis down")
	}
	return f.ids[sessionID], nil
}

// fakeRegistry 模拟既有 Redis Token 白名单。
type fakeRegistry struct {
	mu     sync.Mutex
	tokens map[string]string
}

func newFakeRegistry() *fakeRegistry { return &fakeRegistry{tokens: map[string]string{}} }

func (f *fakeRegistry) SetTokenFlagEx(_ context.Context, userID string, platformID int, token string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[token] = userID
	return nil
}

// fakeKicker 记录被踢下线的平台。
type fakeKicker struct {
	mu        sync.Mutex
	platforms []int32
}

func (f *fakeKicker) Kick(_ context.Context, _ string, platformID int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platforms = append(f.platforms, platformID)
	return nil
}

// stubLogto 是可控的 Logto 校验器替身：只用于验证业务规则分支，
// 真实签名/iss/aud 校验由 logto 包的独立测试覆盖。
type stubLogto struct {
	sub string
	err error
}

func (s *stubLogto) VerifyAccessToken(context.Context, string) (*logto.Identity, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &logto.Identity{Subject: s.sub, TokenType: "jwt"}, nil
}

// newTestService 装配一个不依赖外部中间件的服务实例。
func newTestService(t *testing.T, verifier LogtoVerifier) (*Service, *fakeStore, *fakeRevocations, *fakeKicker, *fakeRegistry) {
	t.Helper()
	store := newFakeStore()
	rev := newFakeRevocations()
	kick := &fakeKicker{}
	reg := newFakeRegistry()
	signer, err := aimtoken.NewSigner("test-secret-please-change", time.Hour, 72*time.Hour)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	svc := New(store, rev, reg, kick, verifier, signer, Config{
		AutoProvision: true,
		NewUserID:     func() string { return "u_test_user" },
	})
	return svc, store, rev, kick, reg
}

func mobileInput(deviceID string) DeviceInput {
	return DeviceInput{
		DeviceID:   deviceID,
		DeviceType: model.DeviceTypeAndroid,
		DeviceName: "Pixel Test",
		Platform:   "android",
		OSVersion:  "Android 16",
		AppVersion: "26.12",
	}
}

func webInput(deviceID string) DeviceInput {
	return DeviceInput{
		DeviceID:   deviceID,
		DeviceType: model.DeviceTypeWeb,
		DeviceName: "Chrome",
		Platform:   "web",
	}
}

func desktopInput(deviceID, platform string) DeviceInput {
	if platform == "" {
		platform = "windows"
	}
	return DeviceInput{
		DeviceID:   deviceID,
		DeviceType: model.DeviceTypeDesktop,
		DeviceName: "AIM Desktop",
		Platform:   platform,
	}
}

// qrLoginWithInput 走完整扫码流程，签发指定 Web/Desktop 设备类型的登录令牌。
func qrLoginWithInput(t *testing.T, svc *Service, userID string, in DeviceInput) *LoginResult {
	t.Helper()
	ctx := context.Background()
	qr, err := svc.CreateQR(ctx, in, "127.0.0.1", "UA")
	if err != nil {
		t.Fatalf("create qr %s: %v", in.DeviceID, err)
	}
	if _, err := svc.ScanQR(ctx, userID, qr.QRCode); err != nil {
		t.Fatalf("scan %s: %v", in.DeviceID, err)
	}
	if _, err := svc.ConfirmQR(ctx, userID, qr.QRLoginID, true); err != nil {
		t.Fatalf("confirm %s: %v", in.DeviceID, err)
	}
	done, err := svc.PollQR(ctx, qr.QRLoginID, qr.PollSecret)
	if err != nil || done.Login == nil {
		t.Fatalf("poll %s: done=%+v err=%v", in.DeviceID, done, err)
	}
	return done.Login
}

func TestExchangeLogtoCreatesUserAndDevice(t *testing.T) {
	svc, store, _, _, reg := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	res, err := svc.ExchangeLogto(context.Background(), "logto-token", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if res.UserID != "u_test_user" {
		t.Fatalf("user_id = %q", res.UserID)
	}
	if res.AccessToken == "" || res.RefreshToken == "" {
		t.Fatal("tokens must not be empty")
	}
	if len(store.devices) != 1 {
		t.Fatalf("devices = %d, want 1", len(store.devices))
	}
	if _, ok := reg.tokens[res.AccessToken]; !ok {
		t.Fatal("access token must be registered in token whitelist")
	}
	// 再次登录：复用用户与设备，不重复建记录。
	again, err := svc.ExchangeLogto(context.Background(), "logto-token", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("second exchange: %v", err)
	}
	if again.UserID != res.UserID || len(store.devices) != 1 {
		t.Fatal("same account+device must reuse user and device rows")
	}
	if again.SessionID == res.SessionID {
		t.Fatal("each login must create a new session")
	}
}

func TestExchangeLogtoRejectsWebAndDesktop(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", webInput("web-device-0001")); !errors.Is(err, ErrMobileOnly) {
		t.Fatalf("web exchange err = %v, want ErrMobileOnly", err)
	}
	in := mobileInput("web-device-0002")
	in.DeviceType = model.DeviceTypeDesktop
	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", in); !errors.Is(err, ErrMobileOnly) {
		t.Fatalf("desktop exchange err = %v, want ErrMobileOnly", err)
	}
}

func TestExchangeLogtoRejectsInvalidDeviceInput(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	in := mobileInput("bad id with space")
	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", in); !errors.Is(err, ErrInvalidDeviceInput) {
		t.Fatalf("err = %v, want ErrInvalidDeviceInput", err)
	}
	in = mobileInput("short")
	if _, err := svc.ExchangeLogto(context.Background(), "logto-token", in); !errors.Is(err, ErrInvalidDeviceInput) {
		t.Fatalf("short device id err = %v, want ErrInvalidDeviceInput", err)
	}
}

func TestExchangeLogtoPropagatesVerificationFailure(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{err: errors.New("bad signature")})
	if _, err := svc.ExchangeLogto(context.Background(), "bad", mobileInput("device-abcdefgh")); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestExchangeLogtoSwitchesDeviceToAnotherUser(t *testing.T) {
	svc, store, rev, kick, reg := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	first, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("shared-device-01"))
	if err != nil {
		t.Fatalf("first exchange: %v", err)
	}
	// 换一个 Logto 账户使用同一 device_id：允许切换账号，旧账号会话立即失效，设备归属转给新账号。
	other := New(store, rev, reg, kick, &stubLogto{sub: "logto-sub-2"},
		mustSigner(t), Config{AutoProvision: true, NewUserID: func() string { return "u_other_user" }})
	second, err := other.ExchangeLogto(context.Background(), "t", mobileInput("shared-device-01"))
	if err != nil {
		t.Fatalf("second exchange on same device: %v", err)
	}
	if second.UserID != "u_other_user" {
		t.Fatalf("second user = %q, want u_other_user", second.UserID)
	}
	dev, err := store.TakeDevice(context.Background(), first.DeviceID)
	if err != nil {
		t.Fatalf("take device: %v", err)
	}
	if dev.UserID != "u_other_user" || dev.Status != model.DeviceStatusActive {
		t.Fatalf("device = %+v, want new owner u_other_user active", dev)
	}
	// 旧账号会话：已进入撤销黑名单，Access Token 无法继续通过认证。
	if !rev.ids[first.SessionID] {
		t.Fatalf("old session %s was not marked revoked", first.SessionID)
	}
	if _, err := svc.Authenticate(context.Background(), first.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("old access token authenticate err = %v, want ErrSessionRevoked", err)
	}
	// 旧账号 Refresh Token 已撤销，不能继续换取令牌。
	if _, err := svc.Refresh(context.Background(), first.RefreshToken, first.DeviceID); err == nil {
		t.Fatal("old refresh token must be rejected after account switch")
	}
	if _, err := svc.Authenticate(context.Background(), second.AccessToken); err != nil {
		t.Fatalf("new access token authenticate: %v", err)
	}
	if len(kick.platforms) == 0 {
		t.Fatal("expected old account websocket to be kicked")
	}
}

func mustSigner(t *testing.T) *aimtoken.Signer {
	t.Helper()
	s, err := aimtoken.NewSigner("test-secret-please-change", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return s
}

func TestRefreshRotatesAndDetectsReplay(t *testing.T) {
	svc, store, rev, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	refreshed, err := svc.Refresh(context.Background(), login.RefreshToken, login.DeviceID)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.RefreshToken == login.RefreshToken {
		t.Fatal("refresh token must rotate")
	}
	if refreshed.SessionID != login.SessionID {
		t.Fatal("refresh must stay in the same session")
	}
	// 把旧 Token 的消费时间推到宽限窗口之外，模拟真正的重放（而不是客户端重试）。
	oldUsed := time.Now().Add(-2 * refreshReuseGrace)
	store.refresh[aimtoken.HashToken(login.RefreshToken)].UsedAt = &oldUsed
	// 旧 Refresh Token 重放：必须被拒，并且整个会话被撤销。
	if _, err := svc.Refresh(context.Background(), login.RefreshToken, login.DeviceID); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("replay err = %v, want ErrRefreshReused", err)
	}
	if !rev.ids[login.SessionID] {
		t.Fatal("replay must revoke the whole session")
	}
	sess, _ := store.TakeSession(context.Background(), login.SessionID)
	if sess.Status != model.SessionStatusRevoked {
		t.Fatalf("session status = %s, want revoked", sess.Status)
	}
	// 新 Refresh Token 也被撤销后不能再刷新。
	if _, err := svc.Refresh(context.Background(), refreshed.RefreshToken, login.DeviceID); err == nil {
		t.Fatal("refresh after revocation must fail")
	}
}

func TestRefreshReissuesWithinGraceWindowForSameDevice(t *testing.T) {
	svc, store, rev, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	// 第一次刷新成功，但客户端侧"响应丢失"，于是用同一个 Refresh Token 重试。
	first, err := svc.Refresh(context.Background(), login.RefreshToken, login.DeviceID)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	second, err := svc.Refresh(context.Background(), login.RefreshToken, login.DeviceID)
	if err != nil {
		t.Fatalf("grace reissue must succeed, got %v", err)
	}
	if second.SessionID != login.SessionID || second.DeviceID != login.DeviceID {
		t.Fatalf("reissue must stay in the same session/device, got %+v", second)
	}
	if second.RefreshToken == first.RefreshToken || second.AccessToken == "" {
		t.Fatal("reissue must mint a fresh token pair")
	}
	if rev.ids[login.SessionID] {
		t.Fatal("grace reissue must not revoke the session")
	}
	sess, err := store.TakeSession(context.Background(), login.SessionID)
	if err != nil || sess.Status != model.SessionStatusActive {
		t.Fatalf("session = %+v, %v, want active", sess, err)
	}
	// 同一已用 Token 从另一台设备使用，仍然判定为重放并撤销会话。
	if _, err := svc.Refresh(context.Background(), login.RefreshToken, "other-device-0001"); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("cross-device replay err = %v, want ErrRefreshReused", err)
	}
	if !rev.ids[login.SessionID] {
		t.Fatal("cross-device replay must revoke the session")
	}
}

func TestRefreshRejectsWrongDeviceAndRevokedDevice(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if _, err := svc.Refresh(context.Background(), login.RefreshToken, "other-device-0001"); !errors.Is(err, ErrInvalidRefresh) {
		t.Fatalf("wrong device err = %v, want ErrInvalidRefresh", err)
	}
	// 撤销设备后不能再刷新。
	if err := svc.RevokeDevice(context.Background(), login.UserID, login.DeviceID, "test"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := svc.Refresh(context.Background(), login.RefreshToken, login.DeviceID); err == nil {
		t.Fatal("refresh on revoked device must fail")
	}
}

func TestAuthenticateRejectsRevokedSession(t *testing.T) {
	svc, _, rev, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if _, err := svc.Authenticate(context.Background(), login.AccessToken); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	rev.ids[login.SessionID] = true
	if _, err := svc.Authenticate(context.Background(), login.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("err = %v, want ErrSessionRevoked", err)
	}
	// 撤销黑名单不可用时必须 fail closed。
	rev.errs = true
	if _, err := svc.Authenticate(context.Background(), login.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized when revocation store fails", err)
	}
}

func TestAuthenticateRejectsForeignSignature(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	foreign, _ := aimtoken.NewSigner("other-secret-xxxxxxxx", time.Hour, time.Hour)
	token, _, err := foreign.IssueAccess("u_test_user", 2, "device-abcdefgh", "sess-1")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := svc.Authenticate(context.Background(), token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestQrLoginHappyPathIssuesTokensExactlyOnce(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, err := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	qr, err := svc.CreateQR(context.Background(), webInput("web-device-0001"), "127.0.0.1", "UA")
	if err != nil {
		t.Fatalf("create qr: %v", err)
	}
	if !strings.HasPrefix(qr.QRCode, "aim://login?ticket=") {
		t.Fatalf("qr_code = %q", qr.QRCode)
	}
	if qr.ExpiresIn != 120 || qr.PollInterval != 2000 {
		t.Fatalf("expires_in=%d poll_interval=%d", qr.ExpiresIn, qr.PollInterval)
	}
	// 扫码前轮询：WAITING
	poll, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret)
	if err != nil || poll.Status != model.QRStatusWaiting {
		t.Fatalf("poll=%v err=%v", poll, err)
	}
	// 移动端扫码：只返回设备信息
	scan, err := svc.ScanQR(context.Background(), login.UserID, qr.QRCode)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if scan.Status != model.QRStatusScanned || scan.DeviceType != model.DeviceTypeWeb {
		t.Fatalf("scan = %+v", scan)
	}
	// 扫码人确认：CONFIRMED
	status, err := svc.ConfirmQR(context.Background(), login.UserID, qr.QRLoginID, true)
	if err != nil || status != model.QRStatusConfirmed {
		t.Fatalf("confirm status=%s err=%v", status, err)
	}
	// 第一次领取：拿到 Web 端 AIM 令牌
	done, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret)
	if err != nil {
		t.Fatalf("poll after confirm: %v", err)
	}
	if done.Status != model.QRStatusCompleted || done.Login == nil {
		t.Fatalf("done = %+v", done)
	}
	if done.Login.UserID != login.UserID || done.Login.Platform != model.DeviceTypeWeb {
		t.Fatalf("login = %+v", done.Login)
	}
	// 第二次领取：必须失败（Token 只能领一次）
	if _, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret); !errors.Is(err, ErrQRAlreadyClaimed) {
		t.Fatalf("second poll err = %v, want ErrQRAlreadyClaimed", err)
	}
}

// TestQrLoginSwitchesSharedWebDeviceBetweenUsers 验证 Web 扫码登录同一设备换账号：
// 新账号接管设备，旧账号在该设备上的 Web 会话/Refresh Token 立即失效并被踢下线。
func TestQrLoginSwitchesSharedWebDeviceBetweenUsers(t *testing.T) {
	ctx := context.Background()
	svc, store, rev, kick, reg := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	firstMobile, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-abcdefgh"))
	if err != nil {
		t.Fatalf("first mobile login: %v", err)
	}
	other := New(store, rev, reg, kick, &stubLogto{sub: "logto-sub-2"},
		mustSigner(t), Config{AutoProvision: true, NewUserID: func() string { return "u_other_user" }})
	secondMobile, err := other.ExchangeLogto(ctx, "t", mobileInput("device-other-0001"))
	if err != nil {
		t.Fatalf("second mobile login: %v", err)
	}
	if secondMobile.UserID == firstMobile.UserID {
		t.Fatalf("test users must differ, both = %s", secondMobile.UserID)
	}

	// 同一浏览器设备先用账号 A 扫码登录。
	qr1, err := svc.CreateQR(ctx, webInput("web-shared-device-01"), "127.0.0.1", "UA")
	if err != nil {
		t.Fatalf("create qr1: %v", err)
	}
	if _, err := svc.ScanQR(ctx, firstMobile.UserID, qr1.QRCode); err != nil {
		t.Fatalf("scan qr1: %v", err)
	}
	if _, err := svc.ConfirmQR(ctx, firstMobile.UserID, qr1.QRLoginID, true); err != nil {
		t.Fatalf("confirm qr1: %v", err)
	}
	done1, err := svc.PollQR(ctx, qr1.QRLoginID, qr1.PollSecret)
	if err != nil || done1.Login == nil {
		t.Fatalf("poll qr1 = %+v err=%v", done1, err)
	}
	firstWeb := done1.Login

	// 账号 B 在同一浏览器设备扫码：允许登录，不能返回 ErrDeviceBound。
	qr2, err := svc.CreateQR(ctx, webInput("web-shared-device-01"), "127.0.0.1", "UA")
	if err != nil {
		t.Fatalf("create qr2: %v", err)
	}
	if _, err := other.ScanQR(ctx, secondMobile.UserID, qr2.QRCode); err != nil {
		t.Fatalf("scan qr2: %v", err)
	}
	if _, err := other.ConfirmQR(ctx, secondMobile.UserID, qr2.QRLoginID, true); err != nil {
		t.Fatalf("confirm qr2: %v", err)
	}
	done2, err := svc.PollQR(ctx, qr2.QRLoginID, qr2.PollSecret)
	if err != nil {
		t.Fatalf("poll qr2 after account switch: %v", err)
	}
	if done2.Login == nil || done2.Login.UserID != secondMobile.UserID || done2.Login.Platform != model.DeviceTypeWeb {
		t.Fatalf("second qr login = %+v", done2.Login)
	}
	dev, err := store.TakeDevice(ctx, "web-shared-device-01")
	if err != nil {
		t.Fatalf("take web device: %v", err)
	}
	if dev.UserID != secondMobile.UserID || dev.Status != model.DeviceStatusActive {
		t.Fatalf("web device = %+v, want owner %s active", dev, secondMobile.UserID)
	}
	if !rev.ids[firstWeb.SessionID] {
		t.Fatalf("old web session %s was not marked revoked", firstWeb.SessionID)
	}
	if _, err := svc.Authenticate(ctx, firstWeb.AccessToken); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("old web token authenticate err = %v, want ErrSessionRevoked", err)
	}
	if _, err := svc.Refresh(ctx, firstWeb.RefreshToken, firstWeb.DeviceID); err == nil {
		t.Fatal("old web refresh token must be rejected after account switch")
	}
	if len(kick.platforms) == 0 {
		t.Fatal("expected old web account websocket to be kicked")
	}
}

func TestQrLoginRejectsWrongPollSecretAndForeignConfirm(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, _ := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))
	qr, err := svc.CreateQR(context.Background(), webInput("web-device-0001"), "127.0.0.1", "UA")
	if err != nil {
		t.Fatalf("create qr: %v", err)
	}
	if _, err := svc.PollQR(context.Background(), qr.QRLoginID, "wrong-secret"); !errors.Is(err, ErrPollSecretInvalid) {
		t.Fatalf("err = %v, want ErrPollSecretInvalid", err)
	}
	if _, err := svc.ScanQR(context.Background(), login.UserID, "not-a-real-ticket"); !errors.Is(err, ErrQRNotFound) {
		t.Fatalf("err = %v, want ErrQRNotFound", err)
	}
	if _, err := svc.ScanQR(context.Background(), login.UserID, qr.QRCode); err != nil {
		t.Fatalf("scan: %v", err)
	}
	// 另一个用户不能确认别人的扫码请求
	if _, err := svc.ConfirmQR(context.Background(), "u_intruder", qr.QRLoginID, true); !errors.Is(err, ErrQRForbidden) && !errors.Is(err, ErrQRState) {
		t.Fatalf("err = %v, want forbidden/state error", err)
	}
	// 重复扫码（已 SCANNED）不能再扫
	if _, err := svc.ScanQR(context.Background(), login.UserID, qr.QRCode); !errors.Is(err, ErrQRState) {
		t.Fatalf("rescan err = %v, want ErrQRState", err)
	}
}

func TestQrRejectAndCancelAreTerminal(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	login, _ := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-abcdefgh"))

	qr, _ := svc.CreateQR(context.Background(), webInput("web-device-0001"), "127.0.0.1", "UA")
	if _, err := svc.ScanQR(context.Background(), login.UserID, qr.QRCode); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if status, err := svc.ConfirmQR(context.Background(), login.UserID, qr.QRLoginID, false); err != nil || status != model.QRStatusRejected {
		t.Fatalf("reject status=%s err=%v", status, err)
	}
	poll, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret)
	if err != nil || poll.Status != model.QRStatusRejected {
		t.Fatalf("poll=%v err=%v", poll, err)
	}

	qr2, _ := svc.CreateQR(context.Background(), webInput("web-device-0002"), "127.0.0.1", "UA")
	if status, err := svc.CancelQR(context.Background(), qr2.QRLoginID, qr2.PollSecret); err != nil || status != model.QRStatusCancelled {
		t.Fatalf("cancel status=%s err=%v", status, err)
	}
	poll2, err := svc.PollQR(context.Background(), qr2.QRLoginID, qr2.PollSecret)
	if err != nil || poll2.Status != model.QRStatusCancelled {
		t.Fatalf("poll2=%v err=%v", poll2, err)
	}
	// 取消后不能再被扫码
	if _, err := svc.ScanQR(context.Background(), login.UserID, qr2.QRCode); !errors.Is(err, ErrQRState) {
		t.Fatalf("scan cancelled err = %v, want ErrQRState", err)
	}
}

func TestQrCreateRejectsMobileDeviceType(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	if _, err := svc.CreateQR(context.Background(), mobileInput("device-abcdefgh"), "127.0.0.1", "UA"); !errors.Is(err, ErrInvalidDeviceInput) {
		t.Fatalf("err = %v, want ErrInvalidDeviceInput", err)
	}
}

func TestPollRateLimited(t *testing.T) {
	svc, _, _, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	qr, _ := svc.CreateQR(context.Background(), webInput("web-device-0001"), "127.0.0.1", "UA")
	for i := 0; i < pollLimit; i++ {
		if _, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret); err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
	}
	if _, err := svc.PollQR(context.Background(), qr.QRLoginID, qr.PollSecret); !errors.Is(err, ErrTooManyPolls) {
		t.Fatalf("err = %v, want ErrTooManyPolls", err)
	}
}

func TestDevicesAndRevoke(t *testing.T) {
	svc, _, rev, kick, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	a, _ := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-android01"))
	b, _ := svc.ExchangeLogto(context.Background(), "t", DeviceInput{
		DeviceID: "device-ios000001", DeviceType: model.DeviceTypeIOS, DeviceName: "iPhone", Platform: "ios",
	})
	list, err := svc.ListDevices(context.Background(), a.UserID, a.DeviceID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("devices = %d, want 2", len(list))
	}
	current := 0
	for _, d := range list {
		if d.IsCurrent {
			current++
			if d.DeviceID != a.DeviceID {
				t.Fatalf("current device = %s", d.DeviceID)
			}
		}
	}
	if current != 1 {
		t.Fatalf("current devices = %d, want 1", current)
	}
	// 移动端只允许一台：后登录的 iOS 已顶掉 Android，旧移动端会话被撤销且按 Android 平台踢线。
	if !rev.ids[a.SessionID] {
		t.Fatal("old mobile session must be revoked when another mobile device logs in")
	}
	if len(kick.platforms) != 1 || kick.platforms[0] != androidPlatformID {
		t.Fatalf("kicked platforms after ios login = %v, want [%d]", kick.platforms, androidPlatformID)
	}
	kick.platforms = nil
	if err := svc.RevokeDevice(context.Background(), a.UserID, b.DeviceID, "test"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if !rev.ids[b.SessionID] {
		t.Fatal("revoked device session must be blacklisted")
	}
	if len(kick.platforms) != 1 || kick.platforms[0] != iosPlatformID {
		t.Fatalf("kicked platforms = %v, want [%d]", kick.platforms, iosPlatformID)
	}
	list, _ = svc.ListDevices(context.Background(), a.UserID, a.DeviceID)
	for _, d := range list {
		if d.DeviceID == b.DeviceID && d.Status != model.DeviceStatusRevoked {
			t.Fatalf("device status = %s, want revoked", d.Status)
		}
	}
	// 撤销别人的设备必须失败
	if err := svc.RevokeDevice(context.Background(), a.UserID, "no-such-device", "test"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("err = %v, want ErrDeviceNotFound", err)
	}
}

func TestLogoutAndLogoutAll(t *testing.T) {
	svc, _, rev, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	a, _ := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-android01"))
	if err := svc.Logout(context.Background(), a.UserID, a.SessionID, androidPlatformID); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if !rev.ids[a.SessionID] {
		t.Fatal("logout must blacklist current session")
	}
	b, _ := svc.ExchangeLogto(context.Background(), "t", mobileInput("device-android02"))
	n, err := svc.LogoutAll(context.Background(), b.UserID)
	if err != nil || n == 0 {
		t.Fatalf("logout all n=%d err=%v", n, err)
	}
	if !rev.ids[b.SessionID] {
		t.Fatal("logout-all must blacklist every session")
	}
}

func TestSingleLoginPerDeviceTypeForWebQr(t *testing.T) {
	svc, store, rev, kick, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	ctx := context.Background()
	mobile, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-android01"))
	if err != nil {
		t.Fatalf("mobile exchange: %v", err)
	}
	qrLogin := func(deviceID string) *LoginResult {
		t.Helper()
		qr, err := svc.CreateQR(ctx, webInput(deviceID), "127.0.0.1", "UA")
		if err != nil {
			t.Fatalf("create qr %s: %v", deviceID, err)
		}
		if _, err := svc.ScanQR(ctx, mobile.UserID, qr.QRCode); err != nil {
			t.Fatalf("scan %s: %v", deviceID, err)
		}
		if _, err := svc.ConfirmQR(ctx, mobile.UserID, qr.QRLoginID, true); err != nil {
			t.Fatalf("confirm %s: %v", deviceID, err)
		}
		done, err := svc.PollQR(ctx, qr.QRLoginID, qr.PollSecret)
		if err != nil || done.Login == nil {
			t.Fatalf("poll %s: done=%+v err=%v", deviceID, done, err)
		}
		return done.Login
	}

	first := qrLogin("web-device-0001")
	kick.platforms = nil
	second := qrLogin("web-device-0002")

	old, err := store.TakeDevice(ctx, "web-device-0001")
	if err != nil {
		t.Fatalf("take old device: %v", err)
	}
	if old.Status != model.DeviceStatusRevoked {
		t.Fatalf("old web device status = %s, want revoked", old.Status)
	}
	if !rev.ids[first.SessionID] {
		t.Fatal("old web session must be revoked when a new web login succeeds")
	}
	if rev.ids[second.SessionID] {
		t.Fatal("new web session must stay active")
	}
	foundKick := false
	for _, p := range kick.platforms {
		if p == webPlatformID {
			foundKick = true
		}
	}
	if !foundKick {
		t.Fatalf("kicked platforms = %v, want web platform %d", kick.platforms, webPlatformID)
	}
}

func TestSingleLoginPerDeviceTypeForMobileRelogin(t *testing.T) {
	svc, store, rev, _, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	ctx := context.Background()
	first, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-android01"))
	if err != nil {
		t.Fatalf("first exchange: %v", err)
	}
	second, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-android02"))
	if err != nil {
		t.Fatalf("second exchange: %v", err)
	}
	old, err := store.TakeDevice(ctx, "device-android01")
	if err != nil {
		t.Fatalf("take old device: %v", err)
	}
	if old.Status != model.DeviceStatusRevoked {
		t.Fatalf("old android device status = %s, want revoked", old.Status)
	}
	if !rev.ids[first.SessionID] || rev.ids[second.SessionID] {
		t.Fatal("only the previous android session should be revoked")
	}
	// 同一设备重新登录：旧会话也必须失效，只保留新会话。
	third, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-android02"))
	if err != nil {
		t.Fatalf("third exchange: %v", err)
	}
	if !rev.ids[second.SessionID] || rev.ids[third.SessionID] {
		t.Fatal("same-device relogin must revoke previous session only")
	}
}

func TestSingleLoginGroupsMobileWebDesktop(t *testing.T) {
	svc, store, rev, kick, _ := newTestService(t, &stubLogto{sub: "logto-sub-1"})
	ctx := context.Background()

	// 三个分组各登录一台：移动端 Android、Web、Windows 桌面端，应同时在线。
	android, err := svc.ExchangeLogto(ctx, "t", mobileInput("device-android01"))
	if err != nil {
		t.Fatalf("android login: %v", err)
	}
	web := qrLoginWithInput(t, svc, android.UserID, webInput("web-device-0001"))
	desktopWin := qrLoginWithInput(t, svc, android.UserID, desktopInput("desktop-device-0001", "windows"))
	activeCount := 0
	for _, d := range store.devices {
		if d.Status == model.DeviceStatusActive {
			activeCount++
		}
	}
	if activeCount != 3 {
		t.Fatalf("active devices = %d, want 3 (mobile + web + desktop)", activeCount)
	}

	// 移动端跨平台互斥：iOS 登录必须顶掉 Android，且不能影响 Web/桌面端。
	kick.platforms = nil
	iosRes, err := svc.ExchangeLogto(ctx, "t", DeviceInput{
		DeviceID: "device-ios00001", DeviceType: model.DeviceTypeIOS, DeviceName: "iPhone", Platform: "ios",
	})
	if err != nil {
		t.Fatalf("ios login: %v", err)
	}
	if d, _ := store.TakeDevice(ctx, android.DeviceID); d.Status != model.DeviceStatusRevoked {
		t.Fatalf("old android status = %s, want revoked", d.Status)
	}
	if !rev.ids[android.SessionID] || rev.ids[iosRes.SessionID] {
		t.Fatal("ios login must revoke previous mobile session only")
	}
	if len(kick.platforms) != 1 || kick.platforms[0] != androidPlatformID {
		t.Fatalf("kicked platforms after ios login = %v, want [%d]", kick.platforms, androidPlatformID)
	}
	if d, _ := store.TakeDevice(ctx, web.DeviceID); d.Status != model.DeviceStatusActive {
		t.Fatal("ios login must not revoke web device")
	}
	if d, _ := store.TakeDevice(ctx, desktopWin.DeviceID); d.Status != model.DeviceStatusActive {
		t.Fatal("ios login must not revoke desktop device")
	}

	// 桌面端只允许一台：macOS 登录顶掉 Windows 桌面端，并按 Windows 平台号踢线。
	kick.platforms = nil
	desktopMac := qrLoginWithInput(t, svc, android.UserID, desktopInput("desktop-device-0002", "macos"))
	if d, _ := store.TakeDevice(ctx, desktopWin.DeviceID); d.Status != model.DeviceStatusRevoked {
		t.Fatalf("old desktop status = %s, want revoked", d.Status)
	}
	if !rev.ids[desktopWin.SessionID] || rev.ids[desktopMac.SessionID] {
		t.Fatal("new desktop login must revoke previous desktop session only")
	}
	if len(kick.platforms) != 1 || kick.platforms[0] != desktopPlatformID {
		t.Fatalf("kicked platforms after mac desktop login = %v, want [%d]", kick.platforms, desktopPlatformID)
	}

	// Linux 桌面端登录顶掉 macOS 桌面端，踢线平台号应识别为 OSX。
	kick.platforms = nil
	desktopLinux := qrLoginWithInput(t, svc, android.UserID, desktopInput("desktop-device-0003", "linux"))
	if d, _ := store.TakeDevice(ctx, desktopMac.DeviceID); d.Status != model.DeviceStatusRevoked {
		t.Fatalf("mac desktop status = %s, want revoked", d.Status)
	}
	if !rev.ids[desktopMac.SessionID] || rev.ids[desktopLinux.SessionID] {
		t.Fatal("linux desktop login must revoke previous desktop session only")
	}
	if len(kick.platforms) != 1 || kick.platforms[0] != osxPlatformID {
		t.Fatalf("kicked platforms after linux desktop login = %v, want [%d]", kick.platforms, osxPlatformID)
	}
	if d, _ := store.TakeDevice(ctx, web.DeviceID); d.Status != model.DeviceStatusActive {
		t.Fatal("desktop re-login must not revoke web device")
	}
	if d, _ := store.TakeDevice(ctx, iosRes.DeviceID); d.Status != model.DeviceStatusActive {
		t.Fatal("desktop re-login must not revoke mobile device")
	}
	if got := svc.platformIDForDevice(&model.Device{DeviceType: model.DeviceTypeDesktop, Platform: "linux"}); got != linuxPlatformID {
		t.Fatalf("linux desktop platform id = %d, want %d", got, linuxPlatformID)
	}
}
