package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aim/aim-server/internal/qr/handler"
	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/protocol"
	"aim/aim-server/internal/qr/repository"
	"aim/aim-server/internal/qr/service"
	"aim/aim-server/pkg/common/servererrs"
	pgdb "aim/aim-server/pkg/common/storage/database/pg"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const qrTestSchema = "aim_qr_it"

func openQRTestDB(t *testing.T) *pgdb.DB {
	t.Helper()
	dsn := os.Getenv("AIM_PG_DSN")
	if dsn == "" {
		t.Skip("AIM_PG_DSN not set, skip real PostgreSQL integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	if _, err := admin.Exec(ctx, "drop schema if exists "+qrTestSchema+" cascade"); err != nil {
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := admin.Exec(ctx, "create schema "+qrTestSchema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	admin.Close()

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "set search_path to "+qrTestSchema)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("test pool: %v", err)
	}
	db := &pgdb.DB{Pool: pool}
	t.Cleanup(func() {
		pool.Close()
		cleanup, err := pgxpool.New(context.Background(), dsn)
		if err == nil {
			_, _ = cleanup.Exec(context.Background(), "drop schema if exists "+qrTestSchema+" cascade")
			cleanup.Close()
		}
	})
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// ---------------- 业务 Service 测试替身（PostgreSQL 仍为真实数据库） ----------------

type fakeFriendService struct {
	mu         sync.Mutex
	users      map[string]*service.UserProfile
	friends    map[string]bool
	blacks     map[string]bool
	pending    map[string]bool
	applyCalls int
	applyErr   error
}

func newFakeFriendService() *fakeFriendService {
	return &fakeFriendService{
		users:   map[string]*service.UserProfile{},
		friends: map[string]bool{},
		blacks:  map[string]bool{},
		pending: map[string]bool{},
	}
}

func pairKey(a, b string) string { return a + "|" + b }

func (f *fakeFriendService) GetUserPublicInfo(ctx context.Context, userID string) (*service.UserProfile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[userID]
	if !ok {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	cp := *u
	return &cp, nil
}

func (f *fakeFriendService) IsFriend(ctx context.Context, a, b string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.friends[pairKey(a, b)] || f.friends[pairKey(b, a)], nil
}

func (f *fakeFriendService) IsBlack(ctx context.Context, a, b string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.blacks[pairKey(a, b)] || f.blacks[pairKey(b, a)], nil
}

func (f *fakeFriendService) HasPendingFriendRequest(ctx context.Context, a, b string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pending[pairKey(a, b)] || f.pending[pairKey(b, a)], nil
}

func (f *fakeFriendService) ApplyToAddFriend(ctx context.Context, from, to, msg, ex string) error {
	f.mu.Lock()
	f.applyCalls++
	err := f.applyErr
	applied := false
	if err == nil {
		f.pending[pairKey(from, to)] = true
		applied = true
	}
	f.mu.Unlock()
	if err == nil && applied {
		return nil
	}
	return err
}

type fakeGroupService struct {
	mu             sync.Mutex
	groups         map[string]*service.GroupProfile
	members        map[string]map[string]int32
	banned         map[string]bool
	pending        map[string]bool
	joinCalls      int
	lastForce      bool
	joinErr        error
	joinHook       func(groupID, userID string, forceApproval bool) error
	onJoinSuccess  func(groupID, userID string, needApproval bool)
	approvalResult bool
}

func newFakeGroupService() *fakeGroupService {
	return &fakeGroupService{
		groups:  map[string]*service.GroupProfile{},
		members: map[string]map[string]int32{},
		banned:  map[string]bool{},
		pending: map[string]bool{},
	}
}

func (g *fakeGroupService) addGroup(id, name string, needVerification int32, owner string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.groups[id] = &service.GroupProfile{
		GroupID:          id,
		GroupName:        name,
		FaceURL:          "https://cdn/" + id + ".png",
		Notification:     "notice-" + id,
		Introduction:     "intro-" + id,
		OwnerUserID:      owner,
		Status:           constant.GroupOk,
		NeedVerification: needVerification,
	}
	g.members[id] = map[string]int32{owner: constant.GroupOwner}
}

func (g *fakeGroupService) setMember(groupID, userID string, role int32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.members[groupID] == nil {
		g.members[groupID] = map[string]int32{}
	}
	g.members[groupID][userID] = role
}

func (g *fakeGroupService) GetGroupPublicInfo(ctx context.Context, groupID string) (*service.GroupProfile, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.groups[groupID]
	if !ok {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	cp := *p
	cp.MemberCount = len(g.members[groupID])
	return &cp, nil
}

func (g *fakeGroupService) GetGroupMemberRole(ctx context.Context, groupID, userID string) (int32, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	role, ok := g.members[groupID][userID]
	if !ok {
		return 0, false, nil
	}
	return role, true, nil
}

func (g *fakeGroupService) GetGroupMemberCount(ctx context.Context, groupID string) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.groups[groupID]; !ok {
		return 0, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	return len(g.members[groupID]), nil
}

func (g *fakeGroupService) IsGroupMember(ctx context.Context, groupID, userID string) (bool, error) {
	_, ok, err := g.GetGroupMemberRole(ctx, groupID, userID)
	return ok, err
}

func (g *fakeGroupService) IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.banned[pairKey(groupID, userID)], nil
}

func (g *fakeGroupService) JoinGroup(ctx context.Context, userID, groupID, reqMsg, ex string, forceApproval bool) (*service.JoinGroupResult, error) {
	if g.joinHook != nil {
		if err := g.joinHook(groupID, userID, forceApproval); err != nil {
			return nil, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.joinCalls++
	g.lastForce = forceApproval
	if g.joinErr != nil {
		return nil, g.joinErr
	}
	p, ok := g.groups[groupID]
	if !ok {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	if _, exists := g.members[groupID][userID]; exists {
		return nil, servererrs.ErrArgs.Wrap()
	}
	needApproval := forceApproval || p.NeedVerification != constant.Directly
	if needApproval {
		g.pending[pairKey(groupID, userID)] = true
	} else {
		g.members[groupID][userID] = constant.GroupOrdinaryUsers
	}
	if g.onJoinSuccess != nil {
		g.onJoinSuccess(groupID, userID, needApproval)
	}
	return &service.JoinGroupResult{NeedApproval: needApproval}, nil
}

type testEnv struct {
	db      *pgdb.DB
	repo    *repository.PostgresInviteRepository
	friends *fakeFriendService
	groups  *fakeGroupService
	svc     *service.Service
	nowMs   int64
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	db := openQRTestDB(t)
	env := &testEnv{
		db:      db,
		repo:    repository.NewPostgresInviteRepository(db),
		friends: newFakeFriendService(),
		groups:  newFakeGroupService(),
		nowMs:   time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC).UnixMilli(),
	}
	env.friends.users["alice"] = &service.UserProfile{UserID: "alice", Nickname: "Alice", FaceURL: "https://cdn/alice.png"}
	env.friends.users["bob"] = &service.UserProfile{UserID: "bob", Nickname: "Bob", FaceURL: "https://cdn/bob.png"}
	env.svc = service.NewService(env.repo, env.friends, env.groups, service.Options{
		BaseURL:         "https://www.alsoapp.com",
		MaxGroupMembers: 5,
		Now:             func() time.Time { return time.UnixMilli(env.nowMs) },
	})
	return env
}

func (e *testEnv) advance(d time.Duration) { e.nowMs += d.Milliseconds() }

// ---------------- 好友邀请 ----------------

func TestFriendInviteCreateReuseResolveAndAccept(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	first, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if first.Token == "" || first.URI != protocol.BuildInviteURL("https://www.alsoapp.com", first.Token) {
		t.Fatalf("unexpected token/uri: %+v", first)
	}
	if first.Invite.TargetID != "alice" || first.Invite.ExpireAt != 0 || first.Invite.UsageLimit != 0 || first.Invite.Status != model.InviteStatusActive {
		t.Fatalf("unexpected friend invite defaults: %+v", first.Invite)
	}
	// 数据库只保存 SHA256(token)，不存在明文。
	var stored string
	if err := env.db.Pool.QueryRow(ctx, `select code_hash from im_invite_code where id=$1`, first.Invite.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != protocol.HashToken(first.Token) || stored == first.Token {
		t.Fatalf("code_hash mismatch: %q", stored)
	}

	reuse, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatalf("reuse create: %v", err)
	}
	if !reuse.Reused || reuse.Token != first.Token || reuse.Invite.ID != first.Invite.ID {
		t.Fatalf("expected reused invite, got %+v", reuse)
	}

	// 解析统一链接。
	resolved, err := env.svc.ResolveInvite(ctx, "https://www.alsoapp.com/invite/"+first.Token)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.InviteType != model.InviteTypeFriend || resolved.User == nil || resolved.User.Nickname != "Alice" {
		t.Fatalf("unexpected resolve: %+v", resolved)
	}
	if resolved.RemainingUses != -1 {
		t.Fatalf("remaining uses=%d, want -1 (unlimited)", resolved.RemainingUses)
	}

	// 自己扫自己的码：拒绝。
	if _, err := env.svc.AcceptFriendInvite(ctx, "alice", first.Token, "", ""); !errors.Is(err, servererrs.ErrCanNotAddYourself) {
		t.Fatalf("self accept err=%v, want ErrCanNotAddYourself", err)
	}

	res, err := env.svc.AcceptFriendInvite(ctx, "bob", first.Token, "hi", `{"from":"qr"}`)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if res.Status != "applied" || res.TargetUserID != "alice" || !res.NeedApproval {
		t.Fatalf("unexpected accept result: %+v", res)
	}
	if env.friends.applyCalls != 1 || !env.friends.pending[pairKey("bob", "alice")] {
		t.Fatalf("friend apply not called exactly once: calls=%d pending=%v", env.friends.applyCalls, env.friends.pending)
	}
	var usageCount int
	var usageStatus model.InviteUsageStatus
	var businessID string
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, first.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 {
		t.Fatalf("usage_count=%d, want 1", usageCount)
	}
	if err := env.db.Pool.QueryRow(ctx, `select status, business_id from im_invite_usage where invite_id=$1 order by id desc limit 1`, first.Invite.ID).Scan(&usageStatus, &businessID); err != nil {
		t.Fatal(err)
	}
	if usageStatus != model.InviteUsageSucceeded || businessID == "" {
		t.Fatalf("usage status=%d business_id=%q", usageStatus, businessID)
	}

	// 重复提交：存在待处理申请时拒绝，且不额外消耗次数。
	if _, err := env.svc.AcceptFriendInvite(ctx, "bob", first.Token, "", ""); !errors.Is(err, servererrs.ErrFriendRequestExists) {
		t.Fatalf("duplicate accept err=%v, want ErrFriendRequestExists", err)
	}
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, first.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 {
		t.Fatalf("duplicate submission consumed usage: %d", usageCount)
	}
}

func TestFriendInviteReuseAfterProcessRestartRotatesToken(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	first, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// 模拟 API 进程重启：内存 Token 缓存丢失，但数据库仍存在有效个人邀请。
	restarted := service.NewService(env.repo, env.friends, env.groups, service.Options{
		BaseURL:         "https://www.alsoapp.com",
		MaxGroupMembers: 5,
		Now:             func() time.Time { return time.UnixMilli(env.nowMs) },
	})
	rotated, err := restarted.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatalf("create after restart: %v", err)
	}
	if rotated.Reused || rotated.Token == first.Token || rotated.RevokedOld != 1 {
		t.Fatalf("expected rotation on cache miss: %+v", rotated)
	}
	if _, err := restarted.ResolveInvite(ctx, first.Token); !errors.Is(err, servererrs.ErrInviteRevoked) {
		t.Fatalf("old token after rotation err=%v, want revoked", err)
	}
	if _, err := restarted.ResolveInvite(ctx, rotated.Token); err != nil {
		t.Fatalf("new token resolve: %v", err)
	}
	var active int
	if err := env.db.Pool.QueryRow(ctx, `select count(*) from im_invite_code where creator_user_id='alice' and invite_type=1 and status=1`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("active personal invites=%d, want 1", active)
	}
}

func TestFriendInvitePrechecksAndRefreshRevokeExpire(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	inv, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// 已是好友。
	env.friends.friends[pairKey("bob", "alice")] = true
	if _, err := env.svc.AcceptFriendInvite(ctx, "bob", inv.Token, "", ""); !errors.Is(err, servererrs.ErrRelationshipAlready) {
		t.Fatalf("already friend err=%v", err)
	}
	delete(env.friends.friends, pairKey("bob", "alice"))

	// 黑名单。
	env.friends.blacks[pairKey("alice", "bob")] = true
	if _, err := env.svc.AcceptFriendInvite(ctx, "bob", inv.Token, "", ""); !errors.Is(err, servererrs.ErrBlockedByPeer) {
		t.Fatalf("blocked err=%v", err)
	}
	delete(env.friends.blacks, pairKey("alice", "bob"))

	// 已有待处理申请。
	env.friends.pending[pairKey("bob", "alice")] = true
	if _, err := env.svc.AcceptFriendInvite(ctx, "bob", inv.Token, "", ""); !errors.Is(err, servererrs.ErrFriendRequestExists) {
		t.Fatalf("pending err=%v", err)
	}
	delete(env.friends.pending, pairKey("bob", "alice"))

	// 刷新：旧 Token 失效，新 Token 可用。
	refreshed, err := env.svc.RefreshFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.Token == inv.Token || refreshed.Invite.ID == inv.Invite.ID || refreshed.RevokedOld != 1 {
		t.Fatalf("unexpected refresh: %+v", refreshed)
	}
	if _, err := env.svc.ResolveInvite(ctx, inv.Token); !errors.Is(err, servererrs.ErrInviteRevoked) {
		t.Fatalf("old token err=%v, want revoked", err)
	}
	if _, err := env.svc.ResolveInvite(ctx, refreshed.Token); err != nil {
		t.Fatalf("new token resolve: %v", err)
	}

	// 撤销后不可用，且非创建者不能撤销。
	if err := env.svc.RevokeInvite(ctx, "bob", refreshed.Invite.ID); !errors.Is(err, servererrs.ErrInviteNoPermission) {
		t.Fatalf("non-creator revoke err=%v", err)
	}
	if err := env.svc.RevokeInvite(ctx, "alice", refreshed.Invite.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := env.svc.ResolveInvite(ctx, refreshed.Token); !errors.Is(err, servererrs.ErrInviteRevoked) {
		t.Fatalf("revoked token err=%v", err)
	}
	// 幂等撤销。
	if err := env.svc.RevokeInvite(ctx, "alice", refreshed.Invite.ID); err != nil {
		t.Fatalf("idempotent revoke: %v", err)
	}

	// 过期：群邀请可设置过期时间。
	env.groups.addGroup("g-expire", "Expire Group", constant.AllNeedVerification, "alice")
	groupInv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{
		GroupID: "g-expire", ExpireSeconds: 60, UsageLimit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.advance(61 * time.Second)
	if _, err := env.svc.ResolveInvite(ctx, groupInv.Token); !errors.Is(err, servererrs.ErrInviteExpired) {
		t.Fatalf("expired resolve err=%v", err)
	}
	if _, err := env.svc.AcceptGroupInvite(ctx, "bob", groupInv.Token, "", ""); !errors.Is(err, servererrs.ErrInviteExpired) {
		t.Fatalf("expired accept err=%v", err)
	}
	var status model.InviteStatus
	if err := env.db.Pool.QueryRow(ctx, `select status from im_invite_code where id=$1`, groupInv.Invite.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != model.InviteStatusExpired {
		t.Fatalf("status=%d, want expired", status)
	}
}

func TestFriendInviteUsageLimitAndBusinessFailureRefund(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	// 先创建个人邀请（可用于自定义次数测试用 group invite 不合适，这里直接创建一个好友邀请并限制次数）
	token, err := protocol.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	nowMs := env.nowMs
	inv, err := env.repo.Create(ctx, &model.InviteCode{
		CodeHash: protocol.HashToken(token), InviteType: model.InviteTypeFriend,
		CreatorUserID: "alice", TargetID: "alice", UsageLimit: 2, Status: model.InviteStatusActive,
		CreatedAt: nowMs, UpdatedAt: nowMs,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 业务失败：refund，不消耗次数。
	env.friends.applyErr = servererrs.ErrBlockedByPeer.Wrap()
	if _, err := env.svc.AcceptFriendInvite(ctx, "bob", token, "", ""); !errors.Is(err, servererrs.ErrBlockedByPeer) {
		t.Fatalf("apply error mapping: %v", err)
	}
	env.friends.applyErr = nil
	var usageCount int
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, inv.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 0 {
		t.Fatalf("usage_count after failure=%d, want 0", usageCount)
	}
	var refunded int
	if err := env.db.Pool.QueryRow(ctx, `select count(*) from im_invite_usage where invite_id=$1 and status=$2`, inv.ID, model.InviteUsageRefunded).Scan(&refunded); err != nil {
		t.Fatal(err)
	}
	if refunded != 1 {
		t.Fatalf("refunded rows=%d, want 1", refunded)
	}

	// 成功使用两次后耗尽。
	for _, u := range []string{"bob", "carol"} {
		env.friends.users[u] = &service.UserProfile{UserID: u, Nickname: u}
		if _, err := env.svc.AcceptFriendInvite(ctx, u, token, "", ""); err != nil {
			t.Fatalf("accept %s: %v", u, err)
		}
	}
	var status model.InviteStatus
	if err := env.db.Pool.QueryRow(ctx, `select usage_count, status from im_invite_code where id=$1`, inv.ID).Scan(&usageCount, &status); err != nil {
		t.Fatal(err)
	}
	if usageCount != 2 || status != model.InviteStatusExhausted {
		t.Fatalf("usage=%d status=%d, want exhausted", usageCount, status)
	}
	if _, err := env.svc.AcceptFriendInvite(ctx, "dave", token, "", ""); !errors.Is(err, servererrs.ErrInviteExhausted) {
		t.Fatalf("exhausted err=%v", err)
	}
}

// ---------------- 群组邀请 ----------------

func TestCreateGroupInvitePermissions(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g1", "Group 1", constant.Directly, "alice")
	env.groups.setMember("g1", "admin", constant.GroupAdmin)
	env.groups.setMember("g1", "member", constant.GroupOrdinaryUsers)

	if _, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g1"}); err != nil {
		t.Fatalf("owner create: %v", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "admin", service.CreateGroupInviteInput{GroupID: "g1", ExpireSeconds: 600, UsageLimit: 3, ApprovalRequired: true}); err != nil {
		t.Fatalf("admin create: %v", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "member", service.CreateGroupInviteInput{GroupID: "g1"}); !errors.Is(err, servererrs.ErrInviteNoPermission) {
		t.Fatalf("ordinary member err=%v, want no permission", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "stranger", service.CreateGroupInviteInput{GroupID: "g1"}); !errors.Is(err, servererrs.ErrInviteNoPermission) {
		t.Fatalf("non-member err=%v, want no permission", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "missing"}); !errors.Is(err, servererrs.ErrInviteTargetNotFound) {
		t.Fatalf("missing group err=%v, want target not found", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g1", UsageLimit: -1}); !errors.Is(err, servererrs.ErrInvalidInviteArgument) {
		t.Fatalf("negative limit err=%v", err)
	}
	if _, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g1", ExpireAt: env.nowMs - 1}); !errors.Is(err, servererrs.ErrInvalidInviteArgument) {
		t.Fatalf("past expire_at err=%v", err)
	}
}

func TestGroupInviteResolveAndDirectJoin(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g1", "Group 1", constant.Directly, "alice")
	env.groups.setMember("g1", "bob", constant.GroupOrdinaryUsers) // 已在群
	env.groups.banned[pairKey("g1", "banned")] = true

	inv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g1", ExpireSeconds: 3600, UsageLimit: 2})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := env.svc.ResolveInvite(ctx, "/invite/"+inv.Token)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.InviteType != model.InviteTypeGroup || resolved.Group == nil || resolved.Group.GroupName != "Group 1" {
		t.Fatalf("unexpected resolve: %+v", resolved)
	}
	if resolved.ApprovalRequired || resolved.RemainingUses != 2 {
		t.Fatalf("unexpected flags: %+v", resolved)
	}

	// 已在群内。
	if _, err := env.svc.AcceptGroupInvite(ctx, "bob", inv.Token, "", ""); !errors.Is(err, servererrs.ErrGroupMemberExists) {
		t.Fatalf("member exists err=%v", err)
	}
	// 被群封禁。
	if _, err := env.svc.AcceptGroupInvite(ctx, "banned", inv.Token, "", ""); !errors.Is(err, servererrs.ErrGroupMemberBanned) {
		t.Fatalf("banned err=%v", err)
	}

	// 直接加入。
	env.friends.users["carol"] = &service.UserProfile{UserID: "carol", Nickname: "Carol"}
	res, err := env.svc.AcceptGroupInvite(ctx, "carol", inv.Token, "let me in", `{"source":"qr"}`)
	if err != nil {
		t.Fatalf("accept group: %v", err)
	}
	if res.Status != "joined" || res.NeedApproval || res.GroupID != "g1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !env.groups.IsMemberJoined("g1", "carol") {
		t.Fatalf("fake group service did not add member")
	}
	var usageCount int
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 {
		t.Fatalf("usage_count=%d, want 1", usageCount)
	}

	// 群已解散：不能新建邀请；已存在的邀请在解析/接受时也必须拒绝。
	env.groups.groups["g-dismissed"] = &service.GroupProfile{GroupID: "g-dismissed", Status: constant.GroupStatusDismissed, OwnerUserID: "alice"}
	env.groups.members["g-dismissed"] = map[string]int32{"alice": constant.GroupOwner}
	if _, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-dismissed"}); !errors.Is(err, servererrs.ErrDismissedAlready) {
		t.Fatalf("create dismissed invite err=%v, want dismissed", err)
	}
	dismissedToken, err := protocol.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.repo.Create(ctx, &model.InviteCode{
		CodeHash: protocol.HashToken(dismissedToken), InviteType: model.InviteTypeGroup,
		CreatorUserID: "alice", TargetID: "g-dismissed", Status: model.InviteStatusActive,
		CreatedAt: env.nowMs, UpdatedAt: env.nowMs,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.ResolveInvite(ctx, dismissedToken); !errors.Is(err, servererrs.ErrDismissedAlready) {
		t.Fatalf("dismissed resolve err=%v", err)
	}
	if _, err := env.svc.AcceptGroupInvite(ctx, "carol", dismissedToken, "", ""); !errors.Is(err, servererrs.ErrDismissedAlready) {
		t.Fatalf("dismissed accept err=%v", err)
	}
}

func TestGroupInviteApprovalRequiredAndAdminReviewFlow(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g-approval", "Approval Group", constant.Directly, "alice")
	env.friends.users["bob"] = &service.UserProfile{UserID: "bob", Nickname: "Bob"}

	inv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{
		GroupID: "g-approval", UsageLimit: 1, ApprovalRequired: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := env.svc.ResolveInvite(ctx, inv.Token)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.ApprovalRequired {
		t.Fatalf("resolve should report approval required")
	}
	res, err := env.svc.AcceptGroupInvite(ctx, "bob", inv.Token, "please approve", "")
	if err != nil {
		t.Fatalf("accept approval invite: %v", err)
	}
	if res.Status != "pending_approval" || !res.NeedApproval {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !env.groups.lastForce {
		t.Fatalf("JoinGroup should be called with forceApproval=true")
	}
	if !env.groups.HasPendingRequest("g-approval", "bob") {
		t.Fatalf("fake group service should hold pending group request")
	}
	if env.groups.IsMemberJoined("g-approval", "bob") {
		t.Fatalf("approval-required invite must not join directly")
	}
	// 审核拒绝默认不退还已消耗次数。
	var usageCount int
	var status model.InviteStatus
	if err := env.db.Pool.QueryRow(ctx, `select usage_count, status from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount, &status); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 || status != model.InviteStatusExhausted {
		t.Fatalf("usage=%d status=%d, want consumed/exhausted", usageCount, status)
	}

	// 群本身需要验证（NeedVerification != Directly）时，即使邀请未要求审核也进入审核流程。
	env.groups.addGroup("g-verify", "Verify Group", constant.AllNeedVerification, "alice")
	inv2, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-verify"})
	if err != nil {
		t.Fatal(err)
	}
	env.friends.users["carol"] = &service.UserProfile{UserID: "carol", Nickname: "Carol"}
	res2, err := env.svc.AcceptGroupInvite(ctx, "carol", inv2.Token, "", "")
	if err != nil {
		t.Fatalf("accept verify group: %v", err)
	}
	if res2.Status != "pending_approval" || !res2.NeedApproval {
		t.Fatalf("unexpected result for group verification: %+v", res2)
	}
}

func TestGroupInviteFullAndJoinFailureRefund(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g-full", "Full Group", constant.Directly, "alice") // 1 member; max 5
	for i := 0; i < 4; i++ {
		env.groups.setMember("g-full", fmt.Sprintf("u%d", i), constant.GroupOrdinaryUsers)
	}
	inv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-full", UsageLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.AcceptGroupInvite(ctx, "bob", inv.Token, "", ""); !errors.Is(err, servererrs.ErrGroupFull) {
		t.Fatalf("group full err=%v", err)
	}
	var usageCount int
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 0 {
		t.Fatalf("full check must not consume usage: %d", usageCount)
	}

	// 业务失败退还预占次数。
	env.groups.members["g-small"] = map[string]int32{"alice": constant.GroupOwner}
	env.groups.groups["g-small"] = &service.GroupProfile{GroupID: "g-small", GroupName: "Small", OwnerUserID: "alice", Status: constant.GroupOk, NeedVerification: constant.Directly}
	inv2, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-small", UsageLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	env.groups.joinErr = servererrs.ErrDismissedAlready.Wrap()
	if _, err := env.svc.AcceptGroupInvite(ctx, "bob", inv2.Token, "", ""); !errors.Is(err, servererrs.ErrDismissedAlready) {
		t.Fatalf("map join error: %v", err)
	}
	env.groups.joinErr = nil
	if err := env.db.Pool.QueryRow(ctx, `select usage_count, status from im_invite_code where id=$1`, inv2.Invite.ID).Scan(&usageCount, new(model.InviteStatus)); err != nil {
		t.Fatal(err)
	}
	if usageCount != 0 {
		t.Fatalf("failed join should refund usage: %d", usageCount)
	}
	// 退款后邀请恢复可用。
	if _, err := env.svc.AcceptGroupInvite(ctx, "bob", inv2.Token, "", ""); err != nil {
		t.Fatalf("accept after refund: %v", err)
	}
}

func TestGroupInviteConcurrentUsageLimit(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g-concurrent", "Concurrent Group", constant.Directly, "alice")
	const limit = 10
	inv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-concurrent", UsageLimit: limit})
	if err != nil {
		t.Fatal(err)
	}

	// 直达仓储层并发预占，验证 PostgreSQL 行锁保证不超发。
	const workers = 40
	var wg sync.WaitGroup
	var success atomic.Int32
	errCh := make(chan error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := env.repo.ReserveUsage(ctx, protocol.HashToken(inv.Token), fmt.Sprintf("u%d", i), model.InviteActionGroupJoin, env.nowMs)
			if err == nil {
				success.Add(1)
				return
			}
			if !errors.Is(err, servererrs.ErrInviteExhausted) {
				errCh <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected reserve error: %v", err)
	}
	if got := success.Load(); got != limit {
		t.Fatalf("success=%d, want %d", got, limit)
	}
	var usageCount, pendingCount int
	var status model.InviteStatus
	if err := env.db.Pool.QueryRow(ctx, `select usage_count, status from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount, &status); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Pool.QueryRow(ctx, `select count(*) from im_invite_usage where invite_id=$1 and status=$2`, inv.Invite.ID, model.InviteUsagePending).Scan(&pendingCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != limit || pendingCount != limit || status != model.InviteStatusExhausted {
		t.Fatalf("usage_count=%d pending=%d status=%d", usageCount, pendingCount, status)
	}
	if _, err := env.repo.ReserveUsage(ctx, protocol.HashToken(inv.Token), "late", model.InviteActionGroupJoin, env.nowMs); !errors.Is(err, servererrs.ErrInviteExhausted) {
		t.Fatalf("late reserve err=%v", err)
	}
}

func TestGroupInviteConcurrentDuplicateSubmission(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g-dup", "Dup Group", constant.Directly, "alice")
	inv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-dup", UsageLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	var wg sync.WaitGroup
	var success atomic.Int32
	var memberExists atomic.Int32
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := env.svc.AcceptGroupInvite(ctx, "bob", inv.Token, "", "")
			switch {
			case err == nil:
				success.Add(1)
			case errors.Is(err, servererrs.ErrGroupMemberExists):
				memberExists.Add(1)
			default:
				t.Errorf("unexpected accept error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if success.Load() != 1 || memberExists.Load() != workers-1 {
		t.Fatalf("success=%d memberExists=%d", success.Load(), memberExists.Load())
	}
	var usageCount int
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 {
		t.Fatalf("duplicate submissions consumed usage_count=%d, want 1", usageCount)
	}
}

func TestFriendInviteConcurrentDuplicateSubmission(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	inv, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	var wg sync.WaitGroup
	var success atomic.Int32
	var exists atomic.Int32
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := env.svc.AcceptFriendInvite(ctx, "bob", inv.Token, "", "")
			switch {
			case err == nil:
				success.Add(1)
			case errors.Is(err, servererrs.ErrFriendRequestExists):
				exists.Add(1)
			default:
				t.Errorf("unexpected accept error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if success.Load() != 1 || exists.Load() != workers-1 {
		t.Fatalf("success=%d exists=%d", success.Load(), exists.Load())
	}
	var usageCount int
	if err := env.db.Pool.QueryRow(ctx, `select usage_count from im_invite_code where id=$1`, inv.Invite.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 1 {
		t.Fatalf("duplicate friend submissions consumed usage_count=%d, want 1", usageCount)
	}
}

func TestInviteListAndRevoke(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.groups.addGroup("g-list", "List Group", constant.Directly, "alice")
	friendInv, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	groupInv, err := env.svc.CreateGroupInvite(ctx, "alice", service.CreateGroupInviteInput{GroupID: "g-list", UsageLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	total, list, err := env.svc.GetInviteList(ctx, "alice", service.ListInvitesInput{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(list) != 2 {
		t.Fatalf("total=%d len=%d", total, len(list))
	}
	ft := model.InviteTypeGroup
	total, list, err = env.svc.GetInviteList(ctx, "alice", service.ListInvitesInput{Page: 1, PageSize: 10, InviteType: &ft})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(list) != 1 || list[0].ID != groupInv.Invite.ID {
		t.Fatalf("group filter failed: total=%d list=%+v", total, list)
	}
	// 其他用户看不到 alice 的邀请。
	total, _, err = env.svc.GetInviteList(ctx, "bob", service.ListInvitesInput{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("bob should not see alice invites: %d", total)
	}
	// 撤销后列表状态更新。
	if err := env.svc.RevokeInvite(ctx, "alice", groupInv.Invite.ID); err != nil {
		t.Fatal(err)
	}
	st := model.InviteStatusRevoked
	total, list, err = env.svc.GetInviteList(ctx, "alice", service.ListInvitesInput{Page: 1, PageSize: 10, Status: &st})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || list[0].ID != groupInv.Invite.ID {
		t.Fatalf("revoked filter failed: total=%d", total)
	}
	// 撤销个人邀请后再创建会生成新 Token。
	if err := env.svc.RevokeInvite(ctx, "alice", friendInv.Invite.ID); err != nil {
		t.Fatal(err)
	}
	again, err := env.svc.CreateFriendInvite(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if again.Token == friendInv.Token || again.Invite.ID == friendInv.Invite.ID {
		t.Fatalf("expected new personal invite after revoke")
	}
}

func TestGroupBanPersistence(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if _, err := env.db.Pool.Exec(ctx,
		`insert into im_group_ban(group_id, user_id, reason, banned_by, created_at) values($1,$2,$3,$4,$5)`,
		"g-ban-table", "bob", "spam", "alice", env.nowMs); err != nil {
		t.Fatal(err)
	}
	banned, err := env.repo.IsGroupBanned(ctx, "g-ban-table", "bob")
	if err != nil || !banned {
		t.Fatalf("IsGroupBanned=%v err=%v, want true", banned, err)
	}
	banned, err = env.repo.IsGroupBanned(ctx, "g-ban-table", "alice")
	if err != nil || banned {
		t.Fatalf("IsGroupBanned(alice)=%v err=%v, want false", banned, err)
	}
}

type apiEnvelope struct {
	ErrCode int             `json:"errCode"`
	ErrMsg  string          `json:"errMsg"`
	Data    json.RawMessage `json:"data"`
}

func doJSON(t *testing.T, router http.Handler, method, path, user, body string) apiEnvelope {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var env apiEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response %s %s: %v body=%s", method, path, err, rec.Body.String())
	}
	return env
}

func TestHTTPHandlersQRFlow(t *testing.T) {
	env := newTestEnv(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if u := c.GetHeader("X-Test-User"); u != "" {
			c.Set(constant.OpUserID, u)
		}
		c.Next()
	})
	g := r.Group("/qr")
	h := handler.New(env.svc)
	g.POST("/friend/create", h.CreateFriendInvite)
	g.POST("/friend/refresh", h.RefreshFriendInvite)
	g.POST("/group/create", h.CreateGroupInvite)
	g.POST("/resolve", h.ResolveInvite)
	g.POST("/friend/accept", h.AcceptFriendInvite)
	g.POST("/group/accept", h.AcceptGroupInvite)
	g.POST("/revoke", h.RevokeInvite)
	g.GET("/list", h.GetInviteList)

	// 未登录上下文拒绝。
	if resp := doJSON(t, r, http.MethodPost, "/qr/friend/create", "", ""); resp.ErrCode == 0 {
		t.Fatalf("expected auth error, got %+v", resp)
	}

	create := doJSON(t, r, http.MethodPost, "/qr/friend/create", "alice", "")
	if create.ErrCode != 0 {
		t.Fatalf("create friend failed: %+v", create)
	}
	var created service.CreateInviteResult
	if err := json.Unmarshal(create.Data, &created); err != nil {
		t.Fatalf("decode create data: %v data=%s", err, create.Data)
	}
	if created.Token == "" || created.URI == "" {
		t.Fatalf("missing token/uri: %+v", created)
	}

	resolve := doJSON(t, r, http.MethodPost, "/qr/resolve", "bob", fmt.Sprintf(`{"uri":%q}`, created.URI))
	if resolve.ErrCode != 0 {
		t.Fatalf("resolve failed: %+v", resolve)
	}
	var resolved service.ResolveResult
	if err := json.Unmarshal(resolve.Data, &resolved); err != nil {
		t.Fatalf("decode resolve data: %v", err)
	}
	if resolved.User == nil || resolved.User.Nickname != "Alice" {
		t.Fatalf("unexpected resolve payload: %+v", resolved)
	}

	accept := doJSON(t, r, http.MethodPost, "/qr/friend/accept", "bob", fmt.Sprintf(`{"token":%q,"req_msg":"hello"}`, created.Token))
	if accept.ErrCode != 0 {
		t.Fatalf("accept friend failed: %+v", accept)
	}
	var accepted service.AcceptFriendInviteResult
	if err := json.Unmarshal(accept.Data, &accepted); err != nil {
		t.Fatalf("decode accept data: %v", err)
	}
	if accepted.Status != "applied" || accepted.TargetUserID != "alice" {
		t.Fatalf("unexpected accept payload: %+v", accepted)
	}

	// 重复提交返回已存在好友申请错误码 1907。
	dup := doJSON(t, r, http.MethodPost, "/qr/friend/accept", "bob", fmt.Sprintf(`{"token":%q}`, created.Token))
	if dup.ErrCode != servererrs.InviteFriendRequestExistsError {
		t.Fatalf("duplicate accept errCode=%d, want %d", dup.ErrCode, servererrs.InviteFriendRequestExistsError)
	}

	// 参数错误：缺少 token。
	missingToken := doJSON(t, r, http.MethodPost, "/qr/friend/accept", "bob", `{}`)
	if missingToken.ErrCode != servererrs.ArgsError {
		t.Fatalf("missing token errCode=%d, want %d", missingToken.ErrCode, servererrs.ArgsError)
	}

	// 列表。
	list := doJSON(t, r, http.MethodGet, "/qr/list?page=1&page_size=10&invite_type=1", "alice", "")
	if list.ErrCode != 0 {
		t.Fatalf("list failed: %+v", list)
	}
	var listData struct {
		Total int64               `json:"total"`
		List  []*model.InviteCode `json:"list"`
	}
	if err := json.Unmarshal(list.Data, &listData); err != nil {
		t.Fatalf("decode list data: %v data=%s", err, list.Data)
	}
	if listData.Total != 1 || len(listData.List) != 1 {
		t.Fatalf("unexpected list: %+v", listData)
	}
	if bytes.Contains(list.Data, []byte(created.Token)) || bytes.Contains(list.Data, []byte("code_hash")) {
		t.Fatalf("list must not expose token or code_hash: %s", list.Data)
	}

	// 非法筛选参数。
	if bad := doJSON(t, r, http.MethodGet, "/qr/list?invite_type=9", "alice", ""); bad.ErrCode == 0 {
		t.Fatalf("expected invalid invite_type error")
	}

	// 群创建与接受。
	env.groups.addGroup("g-http", "HTTP Group", constant.Directly, "alice")
	env.friends.users["carol"] = &service.UserProfile{UserID: "carol", Nickname: "Carol"}
	createGroup := doJSON(t, r, http.MethodPost, "/qr/group/create", "alice", `{"group_id":"g-http","usage_limit":2,"approval_required":false}`)
	if createGroup.ErrCode != 0 {
		t.Fatalf("create group invite failed: %+v", createGroup)
	}
	var groupCreated service.CreateInviteResult
	if err := json.Unmarshal(createGroup.Data, &groupCreated); err != nil {
		t.Fatal(err)
	}
	acceptGroup := doJSON(t, r, http.MethodPost, "/qr/group/accept", "carol", fmt.Sprintf(`{"token":%q}`, groupCreated.Token))
	if acceptGroup.ErrCode != 0 {
		t.Fatalf("accept group failed: %+v", acceptGroup)
	}
	var groupAccepted service.AcceptGroupInviteResult
	if err := json.Unmarshal(acceptGroup.Data, &groupAccepted); err != nil {
		t.Fatal(err)
	}
	if groupAccepted.Status != "joined" || groupAccepted.GroupID != "g-http" {
		t.Fatalf("unexpected group accept: %+v", groupAccepted)
	}

	// 撤销。
	revoke := doJSON(t, r, http.MethodPost, "/qr/revoke", "alice", fmt.Sprintf(`{"invite_id":%d}`, groupCreated.Invite.ID))
	if revoke.ErrCode != 0 {
		t.Fatalf("revoke failed: %+v", revoke)
	}
	revokedResolve := doJSON(t, r, http.MethodPost, "/qr/resolve", "carol", fmt.Sprintf(`{"token":%q}`, groupCreated.Token))
	if revokedResolve.ErrCode != servererrs.InviteRevokedError {
		t.Fatalf("revoked resolve errCode=%d, want %d", revokedResolve.ErrCode, servererrs.InviteRevokedError)
	}
}

func (g *fakeGroupService) IsMemberJoined(groupID, userID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.members[groupID][userID]
	return ok
}

func (g *fakeGroupService) HasPendingRequest(groupID, userID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pending[pairKey(groupID, userID)]
}
