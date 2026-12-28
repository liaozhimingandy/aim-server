package api

// 官方账号 P2 补齐的服务端集成测试：人工审核闸门、平台审核动作、
// PostgreSQL 持久化调度（定时发布 / 认证过期）、停用账号后掐掉待执行投递。
// 与 official_account_it_test.go 一样只在 AIM_TEST_DSN 存在时运行，绝不连生产库。

import (
	"context"
	"testing"
	"time"

	oa "aim/aim-server/pkg/officialaccount"
)

// TestOfficialModerationGate 验证 require_content_review 开关下内容不会自动对外可见。
func TestOfficialModerationGate(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_it_mod_owner"
	fan := "u_official_it_mod_fan"
	seedUser(t, pool, owner)
	seedUser(t, pool, fan)
	t.Cleanup(func() { cleanupAccount(t, pool, testAccountID, owner, fan) })

	data := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": "mod" + time.Now().Format("150405"), "name": "审核测试企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "审核测试企业",
	}, api.CreateAccount), "create")
	accountID, _ := data["official_account_id"].(string)
	testAccountID = accountID
	if accountID == "" {
		t.Fatal("empty account id")
	}

	// 1) 默认不开预审：发布直接 PUBLISHED。
	direct := mustOK(t, callJSON(t, api, owner, "post", map[string]any{
		"official_account_id": accountID, "title": "免审内容", "body": "x", "publish": true,
	}, api.CreatePost), "post-no-review")
	if direct["status"] != "PUBLISHED" {
		t.Fatalf("without review policy post must be PUBLISHED, got %v", direct)
	}

	// 2) 开启预审后发布只落到 DRAFT + PENDING，且对外不可见。
	// 预审开关由平台管理员设置（SET_REVIEW_POLICY），这里直接落库以聚焦发布闸门本身。
	if _, err := pool.Exec(ctx,
		`update im_official_account set require_content_review=true where official_account_id=$1`, accountID); err != nil {
		t.Fatalf("enable review policy: %v", err)
	}
	gated := mustOK(t, callJSON(t, api, owner, "post", map[string]any{
		"official_account_id": accountID, "title": "待审内容", "body": "x", "publish": true,
	}, api.CreatePost), "post-need-review")
	if gated["status"] != "DRAFT" || gated["moderation_status"] != oa.ModerationPending || gated["need_review"] != true {
		t.Fatalf("review-gated post must be DRAFT+PENDING, got %v", gated)
	}
	postID, _ := gated["post_id"].(string)

	// 关注者列表里看不到待审内容。
	feed := mustOK(t, callJSON(t, api, fan, "feed", map[string]any{"official_account_id": accountID}, api.ListPosts), "feed")
	for _, item := range feed["posts"].([]any) {
		if p, ok := item.(map[string]any); ok && p["post_id"] == postID {
			t.Fatalf("pending post leaked into public feed: %v", p)
		}
	}

	// 3) 平台审核通过后，发布状态推进为 PUBLISHED，审核结论 APPROVED。
	adminAPI := &OfficialAccountApi{db: api.db, imAdminIDs: []string{"u_official_it_admin"}}
	reviewed := mustOK(t, callJSON(t, adminAPI, "u_official_it_admin", "admin-review", map[string]any{
		"post_id": postID, "action": "APPROVE", "note": "OK",
	}, adminAPI.AdminReviewPost), "admin-approve")
	if reviewed["status"] != "PUBLISHED" || reviewed["moderation_status"] != oa.ModerationApproved {
		t.Fatalf("approve result unexpected: %v", reviewed)
	}

	// 4) 待审队列按状态可查（管理员）。
	queue := mustOK(t, callJSON(t, adminAPI, "u_official_it_admin", "admin-posts", map[string]any{
		"moderation_status": "APPROVED",
	}, adminAPI.AdminListPosts), "admin-posts")
	if queue["total"].(float64) < 1 {
		t.Fatalf("moderation queue should contain approved post, got %v", queue["total"])
	}

	// 5) 下架：内容变 WITHDRAWN，且公开列表不再返回。
	mustOK(t, callJSON(t, adminAPI, "u_official_it_admin", "admin-takedown", map[string]any{
		"post_id": postID, "action": "TAKEDOWN", "note": "违规",
	}, adminAPI.AdminReviewPost), "admin-takedown")
	var status, moderation string
	if err := pool.QueryRow(ctx,
		`select status, moderation_status from im_official_account_post where post_id=$1`, postID).Scan(&status, &moderation); err != nil {
		t.Fatalf("read post: %v", err)
	}
	if status != "WITHDRAWN" || moderation != oa.ModerationRejected {
		t.Fatalf("takedown result status=%s moderation=%s", status, moderation)
	}

	// 6) 审核动作必须留审计（真实操作人）。
	var actor string
	if err := pool.QueryRow(ctx,
		`select actor_user_id from im_official_account_audit_log
		  where official_account_id=$1 and action='ADMIN_POST_TAKEDOWN' order by created_at desc limit 1`,
		accountID).Scan(&actor); err != nil || actor != "u_official_it_admin" {
		t.Fatalf("moderation audit actor=%q err=%v", actor, err)
	}
}

// TestOfficialSchedulePostAPI 验证定时发布的创建 / 修改 / 取消都走真实 API，
// 并且状态落库为 SCHEDULED + publish_at（可被 cron 领取，不依赖内存 Timer）。
func TestOfficialSchedulePostAPI(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_it_sched_api"
	seedUser(t, pool, owner)
	t.Cleanup(func() { cleanupAccount(t, pool, testAccountID, owner) })

	created := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": "scha" + time.Now().Format("150405"), "name": "定时 API 企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "定时 API 企业",
	}, api.CreateAccount), "create")
	accountID, _ := created["official_account_id"].(string)
	testAccountID = accountID

	post := mustOK(t, callJSON(t, api, owner, "post", map[string]any{
		"official_account_id": accountID, "title": "定时内容", "body": "正文",
	}, api.CreatePost), "post")
	postID, _ := post["post_id"].(string)

	// 1) 过去时间必须被拒。
	mustFail(t, callJSON(t, api, owner, "schedule-past", map[string]any{
		"post_id": postID, "publish_at": time.Now().Add(-time.Hour).UnixMilli(),
	}, api.SchedulePost), "schedule-past")

	// 2) 未来时间 → SCHEDULED。
	first := time.Now().Add(2 * time.Hour)
	mustOK(t, callJSON(t, api, owner, "schedule", map[string]any{
		"post_id": postID, "publish_at": first.UnixMilli(),
	}, api.SchedulePost), "schedule")
	var status string
	var publishAt time.Time
	if err := pool.QueryRow(ctx,
		`select status, publish_at from im_official_account_post where post_id=$1`, postID).Scan(&status, &publishAt); err != nil {
		t.Fatalf("read post: %v", err)
	}
	if status != "SCHEDULED" {
		t.Fatalf("status=%s, want SCHEDULED", status)
	}
	if publishAt.UnixMilli()/1000 != first.UnixMilli()/1000 {
		t.Fatalf("publish_at=%v, want %v", publishAt, first)
	}

	// 3) 修改排期（覆盖）。
	second := time.Now().Add(4 * time.Hour)
	mustOK(t, callJSON(t, api, owner, "reschedule", map[string]any{
		"post_id": postID, "publish_at": second.UnixMilli(),
	}, api.SchedulePost), "reschedule")
	if err := pool.QueryRow(ctx,
		`select publish_at from im_official_account_post where post_id=$1`, postID).Scan(&publishAt); err != nil {
		t.Fatalf("re-read post: %v", err)
	}
	if publishAt.UnixMilli()/1000 != second.UnixMilli()/1000 {
		t.Fatalf("reschedule not applied: %v", publishAt)
	}

	// 4) 取消排期 → DRAFT 且 publish_at 清空。
	mustOK(t, callJSON(t, api, owner, "cancel-schedule", map[string]any{"post_id": postID}, api.CancelScheduledPost), "cancel")
	var cleared *time.Time
	if err := pool.QueryRow(ctx,
		`select status, publish_at from im_official_account_post where post_id=$1`, postID).Scan(&status, &cleared); err != nil {
		t.Fatalf("read after cancel: %v", err)
	}
	if status != "DRAFT" || cleared != nil {
		t.Fatalf("after cancel status=%s publish_at=%v", status, cleared)
	}
	// 5) 取消后再次取消必须报错（幂等语义是「不存在可取消的排期」）。
	mustFail(t, callJSON(t, api, owner, "cancel-again", map[string]any{"post_id": postID}, api.CancelScheduledPost), "cancel-again")
}

// fakeNotifier 记录推送调用，用于验证广播收敛链路（不依赖真实厂商通道）。
type fakeNotifier struct {
	calls int
	users []string
}

func (f *fakeNotifier) NotifyUsers(_ context.Context, userIDs []string, title, content string) error {
	f.calls++
	f.users = append(f.users, userIDs...)
	return nil
}

// TestOfficialBroadcastDrain 验证 StartBroadcast 落的 PENDING 台账能被收敛任务真正推出去，
// 且重复收敛不会重复通知（幂等），账号被停用后剩余 PENDING 会被跳过。
func TestOfficialBroadcastDrain(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_it_drain_owner"
	fanA := "u_official_it_drain_a"
	fanB := "u_official_it_drain_b"
	for _, u := range []string{owner, fanA, fanB} {
		seedUser(t, pool, u)
	}
	t.Cleanup(func() { cleanupAccount(t, pool, testAccountID, owner, fanA, fanB) })

	created := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": "drain" + time.Now().Format("150405"), "name": "收敛测试企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "收敛测试企业",
	}, api.CreateAccount), "create")
	accountID, _ := created["official_account_id"].(string)
	testAccountID = accountID

	post := mustOK(t, callJSON(t, api, owner, "post", map[string]any{
		"official_account_id": accountID, "title": "广播内容", "summary": "摘要", "body": "正文",
		"content_type": "ANNOUNCEMENT", "publish": true,
	}, api.CreatePost), "post")
	postID, _ := post["post_id"].(string)

	// 直接落一条已排队的广播台账（等价于 StartBroadcast 之后、cron 之前的状态）。
	if _, err := pool.Exec(ctx,
		`insert into im_official_account_broadcast
		    (broadcast_id, official_account_id, post_id, status, total_targets)
		 values ('bc_it_drain',$1,$2,'RUNNING',2)`, accountID, postID); err != nil {
		t.Fatalf("seed broadcast: %v", err)
	}
	for _, u := range []string{fanA, fanB} {
		if _, err := pool.Exec(ctx,
			`insert into im_official_account_broadcast_delivery
			    (broadcast_id, official_account_id, user_id, status, attempts)
			 values ('bc_it_drain',$1,$2,'PENDING',0)`, accountID, u); err != nil {
			t.Fatalf("seed delivery: %v", err)
		}
	}

	notifier := &fakeNotifier{}
	res, err := oa.DrainBroadcast(ctx, api.db, "bc_it_drain", oa.DrainOptions{Notifier: notifier})
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if res.Delivered != 2 || res.Pending != 0 {
		t.Fatalf("unexpected drain result: %+v", res)
	}
	if notifier.calls != 1 || len(notifier.users) != 2 {
		t.Fatalf("notifier calls=%d users=%v", notifier.calls, notifier.users)
	}
	var bcStatus string
	if err := pool.QueryRow(ctx,
		`select status from im_official_account_broadcast where broadcast_id='bc_it_drain'`).Scan(&bcStatus); err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	if bcStatus != oa.BroadcastDone {
		t.Fatalf("broadcast status=%s, want DONE", bcStatus)
	}

	// 幂等：再收敛一次不会重复推送。
	again, err := oa.DrainBroadcast(ctx, api.db, "bc_it_drain", oa.DrainOptions{Notifier: notifier})
	if err != nil {
		t.Fatalf("drain again: %v", err)
	}
	if notifier.calls != 1 {
		t.Fatalf("duplicate notification: calls=%d", notifier.calls)
	}
	if again.Status != oa.BroadcastDone {
		t.Fatalf("second drain status=%s", again.Status)
	}
}

// TestOfficialBuiltinAccounts 验证迁移预置的内置官方账号可用：
// 存在、可被身份解析（用户名 → 官方账号）、有传输身份、有 OWNER 成员。
func TestOfficialBuiltinAccounts(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	reader := "u_official_it_builtin_reader"
	seedUser(t, pool, reader)
	t.Cleanup(func() { cleanupAccount(t, pool, "", reader) })

	expected := []struct {
		accountID string
		username  string
		imUserID  string
	}{
		{"oa_aim_team", "aim_team", "u_aim_team"},
		{"oa_aim_security", "aim_security", "u_aim_security"},
		{"oa_aim_product", "aim_product", "u_aim_product"},
		{"oa_aim_help", "aim_help", "u_aim_help"},
	}
	for _, want := range expected {
		var gotUser, gotIM, gotStatus string
		if err := pool.QueryRow(ctx,
			`select username, im_user_id, account_status from im_official_account where official_account_id=$1`,
			want.accountID).Scan(&gotUser, &gotIM, &gotStatus); err != nil {
			t.Fatalf("builtin account %s missing: %v", want.accountID, err)
		}
		if gotUser != want.username || gotIM != want.imUserID || gotStatus != "ACTIVE" {
			t.Fatalf("builtin %s: username=%s im_user=%s status=%s", want.accountID, gotUser, gotIM, gotStatus)
		}
		// 传输身份必须是真实存在的系统用户（私聊靠它走 IM 链路）。
		var nickname string
		var isSystem bool
		if err := pool.QueryRow(ctx,
			`select nickname, coalesce((ex::jsonb->>'is_system')::bool,false) from im_user where user_id=$1`,
			want.imUserID).Scan(&nickname, &isSystem); err != nil {
			t.Fatalf("builtin %s transport user missing: %v", want.accountID, err)
		}
		if !isSystem {
			t.Fatalf("builtin %s transport user must be a system account", want.accountID)
		}
		var owners int
		if err := pool.QueryRow(ctx,
			`select count(*) from im_official_account_member where official_account_id=$1 and role='OWNER'`,
			want.accountID).Scan(&owners); err != nil || owners < 1 {
			t.Fatalf("builtin %s owner count=%d err=%v", want.accountID, owners, err)
		}
	}

	// 客户端从 IM 会话进入时用 im_user_id 反查「对方是不是官方账号」，这里验证内置账号可解析。
	resolved := mustOK(t, callJSON(t, api, reader, "resolve", map[string]any{"im_user_id": "u_aim_security"}, api.ResolveIdentity), "resolve")
	if resolved["official_account_id"] != "oa_aim_security" {
		t.Fatalf("resolve aim_security failed: %v", resolved)
	}
	detail := mustOK(t, callJSON(t, api, reader, "detail-builtin", map[string]any{"username": "aim_help"}, api.AccountDetail), "detail")
	if detail["name"] != "AIM 帮助中心" {
		t.Fatalf("detail aim_help unexpected: %v", detail)
	}
}

// TestOfficialSchedulerAndExpiry 验证持久化调度：定时发布到期推进、认证过期权威判定、
// 停用账号后剩余 PENDING 投递被掐掉。
func TestOfficialSchedulerAndExpiry(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_it_sched_owner"
	fan := "u_official_it_sched_fan"
	seedUser(t, pool, owner)
	seedUser(t, pool, fan)
	t.Cleanup(func() { cleanupAccount(t, pool, testAccountID, owner, fan) })

	created := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": "sch" + time.Now().Format("150405"), "name": "调度测试企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "调度测试企业",
	}, api.CreateAccount), "create")
	accountID, _ := created["official_account_id"].(string)
	testAccountID = accountID

	// 定时发布：直接按调度器视角插入一条已到期的 SCHEDULED 内容。
	var postID string
	if err := pool.QueryRow(ctx,
		`insert into im_official_account_post
		    (post_id, official_account_id, author_user_id, title, summary, body, content_type,
		     media, visibility, status, publish_at, moderation_status)
		 values ('p_it_sched','`+accountID+`',$1,'定时内容','','正文','ANNOUNCEMENT','[]','PUBLIC','SCHEDULED',now()-interval '1 minute','APPROVED')
		 returning post_id`, owner).Scan(&postID); err != nil {
		t.Fatalf("seed scheduled post: %v", err)
	}
	n, err := oa.PublishScheduledPosts(ctx, api.db, 50)
	if err != nil {
		t.Fatalf("publish scheduled: %v", err)
	}
	if n < 1 {
		t.Fatalf("expected at least one scheduled post published, got %d", n)
	}
	var status string
	if err := pool.QueryRow(ctx,
		`select status from im_official_account_post where post_id=$1`, postID).Scan(&status); err != nil || status != "PUBLISHED" {
		t.Fatalf("scheduled post status=%q err=%v", status, err)
	}

	// 认证过期：置为 VERIFIED 且已过期，调度器必须改 EXPIRED 并收回 broadcast 能力。
	if _, err := pool.Exec(ctx,
		`update im_official_account
		    set verification_status='VERIFIED', verification_expires_at=now()-interval '1 hour',
		        capabilities = capabilities || '{"broadcast":true}'::jsonb
		  where official_account_id=$1`, accountID); err != nil {
		t.Fatalf("seed verified account: %v", err)
	}
	expired, err := oa.ExpireVerifications(ctx, api.db, 50)
	if err != nil {
		t.Fatalf("expire verifications: %v", err)
	}
	found := false
	for _, id := range expired {
		if id == accountID {
			found = true
		}
	}
	if !found {
		t.Fatalf("account not expired, got %v", expired)
	}
	var vStatus string
	var hasBroadcast bool
	if err := pool.QueryRow(ctx,
		`select verification_status, coalesce((capabilities->>'broadcast')::bool, false)
		   from im_official_account where official_account_id=$1`, accountID).Scan(&vStatus, &hasBroadcast); err != nil {
		t.Fatalf("read account: %v", err)
	}
	if vStatus != "EXPIRED" {
		t.Fatalf("verification status=%s, want EXPIRED", vStatus)
	}
	if hasBroadcast {
		t.Fatal("broadcast capability must be revoked after verification expiry")
	}

	// 停用账号：剩余 PENDING 投递必须被掐掉，不能继续触达用户。
	if _, err := pool.Exec(ctx,
		`insert into im_official_account_broadcast
		    (broadcast_id, official_account_id, post_id, status, total_targets)
		 values ('bc_it_cancel','`+accountID+`','`+postID+`','RUNNING',1)`); err != nil {
		t.Fatalf("seed broadcast: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`insert into im_official_account_broadcast_delivery
		    (broadcast_id, official_account_id, user_id, status, attempts)
		 values ('bc_it_cancel',$1,$2,'PENDING',0)`, accountID, fan); err != nil {
		t.Fatalf("seed delivery: %v", err)
	}
	skipped, err := oa.CancelAccountDeliveries(ctx, api.db, accountID, "account_disable")
	if err != nil {
		t.Fatalf("cancel deliveries: %v", err)
	}
	if skipped < 1 {
		t.Fatalf("expected pending deliveries canceled, got %d", skipped)
	}
	var deliveryStatus string
	if err := pool.QueryRow(ctx,
		`select status from im_official_account_broadcast_delivery
		  where broadcast_id='bc_it_cancel' and user_id=$1`, fan).Scan(&deliveryStatus); err != nil {
		t.Fatalf("read delivery: %v", err)
	}
	if deliveryStatus != oa.DeliverySkipped {
		t.Fatalf("delivery status=%s, want SKIPPED", deliveryStatus)
	}
}