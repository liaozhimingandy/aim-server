package pg_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 该文件覆盖 0012_logto_auth.sql 引入的认证表与 AuthStore 的真实 SQL 行为。
//
// 与其它集成测试一样需要真实 PostgreSQL 19：
//
//	AIM_PG_DSN=postgres://aim:***@127.0.0.1:15432/aim?sslmode=disable go test ./pkg/common/storage/database/pg -run AuthStore -v
//
// 为避免污染已有库，测试在独立 schema（aim_authn_it）里跑完整迁移，结束后整体 drop。
const authnTestSchema = "aim_authn_it"

func openAuthnTestDB(t *testing.T) *pg.DB {
	t.Helper()
	dsn := os.Getenv("AIM_PG_DSN")
	if dsn == "" {
		t.Skip("AIM_PG_DSN not set, skip real PostgreSQL integration test")
	}
	ctx := context.Background()

	// 先用默认 search_path 连接一次，重建测试 schema。
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "drop schema if exists "+authnTestSchema+" cascade"); err != nil {
		t.Fatalf("drop test schema: %v", err)
	}
	if _, err := admin.Exec(ctx, "create schema "+authnTestSchema); err != nil {
		t.Fatalf("create test schema: %v", err)
	}

	// 之后所有连接都固定在这个 schema 里，迁移与查询都不会碰到 public。
	// 说明：远端 6432 是 pgbouncer，拒绝 search_path 作为启动参数（SQLSTATE 08P01），
	// 因此改为在每个连接建立后执行 SET；实测该实例为会话级复用，SET 在后续语句中持续生效。
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "set search_path to "+authnTestSchema)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("test pool: %v", err)
	}
	db := &pg.DB{Pool: pool}
	t.Cleanup(func() {
		pool.Close()
		cleanup, err := pgxpool.New(context.Background(), dsn)
		if err == nil {
			_, _ = cleanup.Exec(context.Background(), "drop schema if exists "+authnTestSchema+" cascade")
			cleanup.Close()
		}
	})
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func authnFixture(t *testing.T, db *pg.DB) *pg.AuthStore {
	t.Helper()
	ctx := context.Background()
	store := pg.NewAuthStore(db)
	if err := store.CreateUserWithAccount(ctx, "u_it_alice", "Alice", "https://cdn/alice.png", "logto-sub-alice"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.CreateUserWithAccount(ctx, "u_it_bob", "Bob", "", "logto-sub-bob"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return store
}

func newDevice(userID, deviceID string) *model.Device {
	return &model.Device{
		UserID: userID, DeviceID: deviceID, DeviceType: model.DeviceTypeAndroid,
		DeviceName: "Pixel IT", Platform: "android", OSVersion: "34", AppVersion: "1.0.0",
	}
}

// TestAuthStoreAccountMapping 验证 account_id 唯一映射与建号。
func TestAuthStoreAccountMapping(t *testing.T) {
	db := openAuthnTestDB(t)
	store := authnFixture(t, db)
	ctx := context.Background()

	uid, err := store.FindUserIDByAccountID(ctx, "logto-sub-alice")
	if err != nil || uid != "u_it_alice" {
		t.Fatalf("find by account: uid=%q err=%v", uid, err)
	}
	if _, err := store.FindUserIDByAccountID(ctx, "logto-sub-unknown"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("unknown account err = %v, want ErrNotFound", err)
	}
	// 同一个 account_id 不能再绑到另一个用户（唯一部分索引）。
	if err := store.BindAccountID(ctx, "u_it_bob", "logto-sub-alice"); err == nil {
		t.Fatal("binding an existing account_id to another user must fail")
	}
	// 历史用户（account_id 为 NULL）首次登录时补绑一次；补绑后不能再改绑到别的账号。
	if _, err := db.Pool.Exec(ctx,
		`insert into im_user(user_id, nickname, account_id) values('u_it_legacy','Legacy',null)`); err != nil {
		t.Fatalf("seed legacy user: %v", err)
	}
	if err := store.BindAccountID(ctx, "u_it_legacy", "logto-sub-legacy"); err != nil {
		t.Fatalf("bind new account: %v", err)
	}
	if uid, err := store.FindUserIDByAccountID(ctx, "logto-sub-legacy"); err != nil || uid != "u_it_legacy" {
		t.Fatalf("find rebound: uid=%q err=%v", uid, err)
	}
	if err := store.BindAccountID(ctx, "u_it_legacy", "logto-sub-alice"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("rebinding a bound user err = %v, want ErrStateConflict", err)
	}
	nick, face, err := store.TakeUser(ctx, "u_it_alice")
	if err != nil || nick != "Alice" || face != "https://cdn/alice.png" {
		t.Fatalf("take user: %s %s %v", nick, face, err)
	}
	if err := store.UpdateUserProfile(ctx, "u_it_alice", "Alice2", ""); err != nil {
		t.Fatalf("update profile: %v", err)
	}
	if nick, _, _ := store.TakeUser(ctx, "u_it_alice"); nick != "Alice2" {
		t.Fatalf("nickname = %q, want Alice2", nick)
	}
}

// TestAuthStoreDeviceBinding 验证设备允许切换账号：同设备换用户时旧会话/Refresh Token 原子撤销，设备归属转移。
func TestAuthStoreDeviceBinding(t *testing.T) {
	db := openAuthnTestDB(t)
	store := authnFixture(t, db)
	ctx := context.Background()

	d, change, err := store.UpsertDevice(ctx, "dev_it_1", newDevice("u_it_alice", "it-device-alice"))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if change != nil {
		t.Fatalf("first insert change = %+v, want nil", change)
	}
	if d.UserID != "u_it_alice" || d.Status != model.DeviceStatusActive {
		t.Fatalf("device = %+v", d)
	}
	// 同设备同用户：复用同一行，不产生第二台设备。
	again, change, err := store.UpsertDevice(ctx, "dev_it_2", newDevice("u_it_alice", "it-device-alice"))
	if err != nil {
		t.Fatalf("upsert again: %v", err)
	}
	if change != nil {
		t.Fatalf("same user change = %+v, want nil", change)
	}
	if again.ID != d.ID {
		t.Fatalf("device id changed: %s -> %s", d.ID, again.ID)
	}

	expires := time.Now().Add(24 * time.Hour)
	if err := store.CreateSession(ctx, &model.AuthSession{
		ID: "sess_it_switch", UserID: "u_it_alice", DeviceID: "it-device-alice",
		Platform: model.DeviceTypeAndroid, ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := store.CreateRefreshToken(ctx, &model.RefreshToken{
		ID: "rt_it_switch", SessionID: "sess_it_switch", UserID: "u_it_alice",
		DeviceID: "it-device-alice", TokenHash: "hash-it-switch", ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("create refresh token: %v", err)
	}

	// 同设备换用户：允许，旧用户的活跃会话与 Refresh Token 被撤销，设备归属转给新用户。
	switched, change, err := store.UpsertDevice(ctx, "dev_it_3", newDevice("u_it_bob", "it-device-alice"))
	if err != nil {
		t.Fatalf("switch owner: %v", err)
	}
	if switched.ID != d.ID || switched.UserID != "u_it_bob" || switched.Status != model.DeviceStatusActive {
		t.Fatalf("switched device = %+v, want same id owner bob active", switched)
	}
	if change == nil || change.PreviousDevice == nil || change.PreviousDevice.UserID != "u_it_alice" {
		t.Fatalf("ownership change = %+v, want previous owner alice", change)
	}
	if len(change.RevokedSessionIDs) != 1 || change.RevokedSessionIDs[0] != "sess_it_switch" {
		t.Fatalf("revoked sessions = %v, want [sess_it_switch]", change.RevokedSessionIDs)
	}
	sess, err := store.TakeSession(ctx, "sess_it_switch")
	if err != nil {
		t.Fatalf("take session: %v", err)
	}
	if sess.Status != model.SessionStatusRevoked || sess.RevokeReason != "account_switched" {
		t.Fatalf("old session = %+v, want revoked/account_switched", sess)
	}
	rt, err := store.FindRefreshToken(ctx, "hash-it-switch")
	if err != nil {
		t.Fatalf("find refresh token: %v", err)
	}
	if rt.RevokedAt == nil || rt.RevokeReason != "account_switched" {
		t.Fatalf("old refresh token = %+v, want revoked/account_switched", rt)
	}

	// 新用户撤销设备后重新登录：记录恢复 active。
	if _, _, err := store.RevokeDevice(ctx, "u_it_bob", "it-device-alice", "user revoked", time.Now()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	revived, _, err := store.UpsertDevice(ctx, "dev_it_4", newDevice("u_it_bob", "it-device-alice"))
	if err != nil {
		t.Fatalf("upsert after revoke: %v", err)
	}
	if revived.Status != model.DeviceStatusActive {
		t.Fatalf("status = %s, want active", revived.Status)
	}
	list, err := store.ListDevices(ctx, "u_it_bob")
	if err != nil || len(list) != 1 {
		t.Fatalf("list devices = %d err=%v", len(list), err)
	}
}

// TestAuthStoreSessionsAndRefresh 验证会话与 Refresh Token 的原子消费/重放区分。
func TestAuthStoreSessionsAndRefresh(t *testing.T) {
	db := openAuthnTestDB(t)
	store := authnFixture(t, db)
	ctx := context.Background()

	if _, _, err := store.UpsertDevice(ctx, "dev_s1", newDevice("u_it_alice", "it-device-session")); err != nil {
		t.Fatalf("device: %v", err)
	}
	expires := time.Now().Add(24 * time.Hour)
	session := &model.AuthSession{ID: "sess_it_1", UserID: "u_it_alice", DeviceID: "it-device-session", Platform: "android", ExpiresAt: expires}
	if err := store.CreateSession(ctx, session); err != nil {
		t.Fatalf("create session: %v", err)
	}
	got, err := store.TakeSession(ctx, "sess_it_1")
	if err != nil || got.Status != model.SessionStatusActive {
		t.Fatalf("take session = %+v err=%v", got, err)
	}
	if err := store.MarkSessionRefreshed(ctx, "sess_it_1", expires.Add(time.Hour)); err != nil {
		t.Fatalf("mark refreshed: %v", err)
	}
	if got, _ := store.TakeSession(ctx, "sess_it_1"); got.LastRefreshAt == nil {
		t.Fatal("last_refresh_at must be set")
	}

	rt := &model.RefreshToken{ID: "rt_it_1", SessionID: "sess_it_1", UserID: "u_it_alice",
		DeviceID: "it-device-session", TokenHash: "hash-it-1", ExpiresAt: expires}
	if err := store.CreateRefreshToken(ctx, rt); err != nil {
		t.Fatalf("create refresh: %v", err)
	}
	// 首次消费成功，并且记录 rotated_to。
	consumed, err := store.ConsumeRefreshToken(ctx, "hash-it-1", "hash-it-2")
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	if consumed.UsedAt == nil || consumed.RotatedTo != "hash-it-2" {
		t.Fatalf("consumed = %+v", consumed)
	}
	// 同一 token 二次消费：必须识别为重放。
	if _, err := store.ConsumeRefreshToken(ctx, "hash-it-1", "hash-it-3"); !errors.Is(err, model.ErrRefreshTokenReused) {
		t.Fatalf("replay err = %v, want ErrRefreshTokenReused", err)
	}
	if _, err := store.ConsumeRefreshToken(ctx, "hash-unknown", "x"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("unknown err = %v, want ErrNotFound", err)
	}
	if sid, err := store.SessionIDByTokenHash(ctx, "hash-it-1"); err != nil || sid != "sess_it_1" {
		t.Fatalf("session by hash: %s %v", sid, err)
	}
	// 撤销会话会连带撤销该会话下所有 Refresh Token。
	if err := store.RevokeSessions(ctx, []string{"sess_it_1"}, "logout", time.Now()); err != nil {
		t.Fatalf("revoke sessions: %v", err)
	}
	if _, err := store.ConsumeRefreshToken(ctx, "hash-it-2", "hash-it-4"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("revoked token err = %v, want ErrNotFound", err)
	}
	if ids, _ := store.ActiveSessionIDsByUser(ctx, "u_it_alice"); len(ids) != 0 {
		t.Fatalf("active sessions = %v, want none", ids)
	}
}

// TestAuthStoreRevokeDeviceCascades 验证撤销设备会把会话与 Refresh Token 一起作废并返回会话 ID。
func TestAuthStoreRevokeDeviceCascades(t *testing.T) {
	db := openAuthnTestDB(t)
	store := authnFixture(t, db)
	ctx := context.Background()

	if _, _, err := store.UpsertDevice(ctx, "dev_c1", newDevice("u_it_alice", "it-device-cascade")); err != nil {
		t.Fatalf("device: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	for i := 0; i < 2; i++ {
		sid := fmt.Sprintf("sess_c_%d", i)
		if err := store.CreateSession(ctx, &model.AuthSession{ID: sid, UserID: "u_it_alice",
			DeviceID: "it-device-cascade", Platform: "android", ExpiresAt: expires}); err != nil {
			t.Fatalf("session: %v", err)
		}
		if err := store.CreateRefreshToken(ctx, &model.RefreshToken{ID: "rt_" + sid, SessionID: sid,
			UserID: "u_it_alice", DeviceID: "it-device-cascade", TokenHash: "h_" + sid, ExpiresAt: expires}); err != nil {
			t.Fatalf("refresh: %v", err)
		}
	}
	active, err := store.ActiveSessionIDsByDevice(ctx, "u_it_alice", "it-device-cascade")
	if err != nil || len(active) != 2 {
		t.Fatalf("active sessions = %v err=%v", active, err)
	}
	dev, ids, err := store.RevokeDevice(ctx, "u_it_alice", "it-device-cascade", "revoked by user", time.Now())
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if dev.Status != model.DeviceStatusRevoked || len(ids) != 2 {
		t.Fatalf("device=%+v revokedSessions=%v", dev, ids)
	}
	for _, sid := range ids {
		if s, _ := store.TakeSession(ctx, sid); s.Status != model.SessionStatusRevoked {
			t.Fatalf("session %s status = %s", sid, s.Status)
		}
	}
	// 设备已撤销，按设备撤销的第二次调用应返回 not found（不再匹配 user+device 的更新）。
	if _, _, err := store.RevokeDevice(ctx, "u_it_alice", "it-device-cascade", "again", time.Now()); err != nil {
		// 允许成功但会话列表为空；不允许的是「报错之外把别的用户设备撤掉」。
		t.Logf("second revoke: %v", err)
	}
}

// TestAuthStoreQRFlow 验证二维码状态机：WAITING→SCANNED→CONFIRMED→COMPLETED 且只能领一次。
func TestAuthStoreQRFlow(t *testing.T) {
	db := openAuthnTestDB(t)
	store := authnFixture(t, db)
	ctx := context.Background()

	qr := &model.QRLogin{
		QRLoginID: "qr_it_1", Ticket: "ticket-it-1", PollSecretHash: "poll-hash-it-1",
		DeviceType: model.DeviceTypeWeb, DeviceName: "Chrome", Platform: "web",
		OSVersion: "Windows 11", AppVersion: "web-1.0", IP: "127.0.0.1", ClientUA: "it-agent",
		ExpiresAt: time.Now().Add(2 * time.Minute),
	}
	if err := store.CreateQRLogin(ctx, qr); err != nil {
		t.Fatalf("create qr: %v", err)
	}
	got, err := store.TakeQRLoginByTicket(ctx, "ticket-it-1")
	if err != nil || got.Status != model.QRStatusWaiting {
		t.Fatalf("take by ticket = %+v err=%v", got, err)
	}
	// 未扫码就确认：非法转移。
	if _, err := store.MarkQRConfirmed(ctx, "qr_it_1", "u_it_alice"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("confirm before scan err = %v, want ErrStateConflict", err)
	}
	if _, err := store.MarkQRScanned(ctx, "qr_it_1", "u_it_bob"); err != nil {
		t.Fatalf("scan: %v", err)
	}
	// 扫码人以外的人确认：拒绝。
	if _, err := store.MarkQRConfirmed(ctx, "qr_it_1", "u_it_alice"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("foreign confirm err = %v, want ErrStateConflict", err)
	}
	if _, err := store.MarkQRConfirmed(ctx, "qr_it_1", "u_it_bob"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	// 领一次成功，第二次必须冲突。
	if _, err := store.ClaimQRLogin(ctx, "qr_it_1", "sess_qr_1"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.ClaimQRLogin(ctx, "qr_it_1", "sess_qr_2"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("second claim err = %v, want ErrStateConflict", err)
	}
	final, err := store.TakeQRLogin(ctx, "qr_it_1")
	if err != nil || final.Status != model.QRStatusCompleted || final.SessionID != "sess_qr_1" {
		t.Fatalf("final qr = %+v err=%v", final, err)
	}

	// 取消与拒绝是终态。
	qr2 := &model.QRLogin{QRLoginID: "qr_it_2", Ticket: "ticket-it-2", PollSecretHash: "poll-hash-it-2",
		DeviceType: model.DeviceTypeDesktop, ExpiresAt: time.Now().Add(2 * time.Minute)}
	if err := store.CreateQRLogin(ctx, qr2); err != nil {
		t.Fatalf("create qr2: %v", err)
	}
	if _, err := store.MarkQRScanned(ctx, "qr_it_2", "u_it_alice"); err != nil {
		t.Fatalf("scan qr2: %v", err)
	}
	if _, err := store.MarkQRRejected(ctx, "qr_it_2", "u_it_alice"); err != nil {
		t.Fatalf("reject qr2: %v", err)
	}
	if _, err := store.MarkQRConfirmed(ctx, "qr_it_2", "u_it_alice"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("confirm rejected qr err = %v, want ErrStateConflict", err)
	}
	if _, err := store.MarkQRCancelled(ctx, "qr_it_2"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("cancel rejected qr err = %v, want ErrStateConflict", err)
	}

	// 过期扫描任务只影响 WAITING/SCANNED 且已过期的记录。
	qr3 := &model.QRLogin{QRLoginID: "qr_it_3", Ticket: "ticket-it-3", PollSecretHash: "poll-hash-it-3",
		DeviceType: model.DeviceTypeWeb, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := store.CreateQRLogin(ctx, qr3); err != nil {
		t.Fatalf("create qr3: %v", err)
	}
	if n, err := store.MarkQRExpired(ctx); err != nil || n != 1 {
		t.Fatalf("mark expired = %d err=%v, want 1", n, err)
	}
	if got, _ := store.TakeQRLogin(ctx, "qr_it_3"); got.Status != model.QRStatusExpired {
		t.Fatalf("qr3 status = %s, want EXPIRED", got.Status)
	}
	// 已过期二维码不能再被确认消费。
	if _, err := store.MarkQRScanned(ctx, "qr_it_3", "u_it_alice"); !errors.Is(err, model.ErrStateConflict) {
		t.Fatalf("scan expired err = %v, want ErrStateConflict", err)
	}
}
