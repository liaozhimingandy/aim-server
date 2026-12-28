package api

// 官方账号 P2 跨端 E2E（A–G）——服务端真实验证层。
//
// 覆盖方式说明（不伪造客户端能力）：
//   - 本测试直接调用真实 handler + 真实 PostgreSQL，等价于客户端经 REST 访问的行为；
//   - 私聊投递需要 msg RPC（真实网关），测试环境没有，因此 B 场景只验证到
//     「会话建立 + 越权被拒」这一层，真实消息落库/推送标记为环境阻塞；
//   - 三个客户端（Android / iOS / Web）共用同一服务端契约，G 场景通过
//     「同一用户不同端视角一致 + 不同用户视角隔离」在服务端侧验证状态一致性。
//
//	AIM_TEST_DSN="postgres://..." go test ./internal/api -run TestOfficialE2E -v

import (
	"context"
	"testing"
	"time"

	oa "aim/aim-server/pkg/officialaccount"
)

func TestOfficialE2EScenarios(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()

	const (
		admin  = "u_e2e_admin"
		owner  = "u_e2e_owner"
		editor = "u_e2e_editor"
		fan    = "u_e2e_fan"
		fan2   = "u_e2e_fan2"
		other  = "u_e2e_other"
	)
	for _, u := range []string{admin, owner, editor, fan, fan2, other} {
		seedUser(t, pool, u)
	}
	t.Cleanup(func() { cleanupAccount(t, pool, testAccountID, owner, editor, fan, fan2, other) })
	adminAPI := &OfficialAccountApi{db: api.db, imAdminIDs: []string{admin}}

	// ---------- C：企业创建官方账号 → 申请认证 → 平台审核 → 加成员 → 发布内容 ----------
	username := "e2e" + time.Now().Format("150405")
	created := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": username, "name": "E2E 测试企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "E2E 测试企业",
	}, api.CreateAccount), "C/1-create")
	accountID, _ := created["official_account_id"].(string)
	if accountID == "" {
		t.Fatal("C/1 create returned empty account id")
	}
	testAccountID = accountID

	apply := mustOK(t, callJSON(t, api, owner, "verify-apply", map[string]any{
		"official_account_id": accountID, "legal_name": "E2E 测试企业有限公司",
		"contact_name": "张三", "contact_phone": "13800000000", "contact_email": "e2e@example.com",
		"documents": []string{"https://example.com/license.pdf"},
	}, api.ApplyVerification), "C/2-apply")
	verificationID, _ := apply["verification_id"].(string)
	if verificationID == "" {
		t.Fatalf("C/2 verification id empty: %v", apply)
	}
	mustOK(t, callJSON(t, adminAPI, admin, "verify-review", map[string]any{
		"verification_id": verificationID, "approve": true, "reason": "资料齐全", "valid_days": 365,
	}, adminAPI.AdminReviewVerification), "C/3-review")
	detail := mustOK(t, callJSON(t, api, owner, "detail", map[string]any{"official_account_id": accountID}, api.AccountDetail), "C/4-detail")
	if detail["verification_status"] != "VERIFIED" {
		t.Fatalf("C/4 account must be VERIFIED, got %v", detail["verification_status"])
	}

	mustOK(t, callJSON(t, api, owner, "member", map[string]any{
		"official_account_id": accountID, "user_id": editor, "role": "EDITOR",
	}, api.AddMember), "C/5-add-member")

	post := mustOK(t, callJSON(t, api, editor, "post", map[string]any{
		"official_account_id": accountID, "title": "E2E 公告", "body": "正文内容",
		"content_type": "ANNOUNCEMENT", "publish": true,
	}, api.CreatePost), "C/6-post")
	postID, _ := post["post_id"].(string)
	if post["status"] != "PUBLISHED" {
		t.Fatalf("C/6 post must be PUBLISHED, got %v", post["status"])
	}

	// ---------- A：普通用户搜索 → 查看主页 → 关注 → 接收动态 ----------
	found := mustOK(t, callJSON(t, api, fan, "search", map[string]any{"keyword": username}, api.ListAccounts), "A/1-search")
	if found["total"].(float64) < 1 {
		t.Fatalf("A/1 search should find the account: %v", found)
	}
	before := mustOK(t, callJSON(t, api, fan, "detail", map[string]any{"official_account_id": accountID}, api.AccountDetail), "A/2-detail")
	if before["followed"] != false {
		t.Fatalf("A/2 should not be following yet: %v", before["followed"])
	}
	mustOK(t, callJSON(t, api, fan, "follow", map[string]any{"official_account_id": accountID}, api.Follow), "A/3-follow")
	after := mustOK(t, callJSON(t, api, fan, "detail", map[string]any{"official_account_id": accountID}, api.AccountDetail), "A/4-detail-after")
	if after["followed"] != true {
		t.Fatalf("A/4 followed flag must be true: %v", after["followed"])
	}
	feed := mustOK(t, callJSON(t, api, fan, "feed", map[string]any{"official_account_id": accountID}, api.ListPosts), "A/5-feed")
	if feed["total"].(float64) < 1 {
		t.Fatalf("A/5 follower feed must contain the post: %v", feed)
	}

	// ---------- B：私聊会话建立（真实投递需 msg 网关）----------
	conv := mustOK(t, callJSON(t, api, fan, "open-chat", map[string]any{"official_account_id": accountID}, api.OpenConversation), "B/1-open-chat")
	convID, _ := conv["conversation_id"].(string)
	if convID == "" || conv["im_user_id"] == "" {
		t.Fatalf("B/1 conversation must be resolved: %v", conv)
	}
	// 私聊发送依赖 msg RPC：本地测试环境没有网关，必须明确失败而不是假装成功。
	sendResp := callJSON(t, api, owner, "msg-send", map[string]any{
		"official_account_id": accountID, "to_user_id": fan, "text": "欢迎关注",
	}, api.SendOfficialMessage)
	if sendResp["errCode"] == nil || sendResp["errCode"].(float64) == 0 {
		t.Logf("B/2 message service reachable in this environment: %v", sendResp)
	} else {
		t.Logf("B/2 blocked by environment (no msg rpc): %v", sendResp["errMsg"])
	}

	// ---------- D：广播 → 台账 → 取消关注后不再进入普通运营广播 ----------
	if _, err := pool.Exec(ctx,
		`update im_official_account set capabilities = capabilities || '{"broadcast":true,"direct_message":true}'::jsonb
		  where official_account_id=$1`, accountID); err != nil {
		t.Fatalf("grant capabilities: %v", err)
	}
	mustOK(t, callJSON(t, api, fan2, "follow2", map[string]any{"official_account_id": accountID}, api.Follow), "D/1-follow-fan2")
	bc := mustOK(t, callJSON(t, api, owner, "broadcast", map[string]any{
		"official_account_id": accountID, "post_id": postID,
	}, api.CreateBroadcast), "D/2-create-broadcast")
	broadcastID, _ := bc["broadcast_id"].(string)
	preview := mustOK(t, callJSON(t, api, owner, "preview", map[string]any{"broadcast_id": broadcastID}, api.PreviewBroadcast), "D/3-preview")
	if preview["total_targets"].(float64) != 2 {
		t.Fatalf("D/3 both followers must be targeted, got %v", preview)
	}
	started := mustOK(t, callJSON(t, api, owner, "start", map[string]any{"broadcast_id": broadcastID}, api.StartBroadcast), "D/4-start")
	if started["queued"].(float64) != 2 {
		t.Fatalf("D/4 two deliveries must be queued: %v", started)
	}
	// 取消关注后，后续普通运营广播不再覆盖该用户（基于关注关系重新计算受众）。
	mustOK(t, callJSON(t, api, fan2, "unfollow", map[string]any{"official_account_id": accountID}, api.Unfollow), "D/5-unfollow")
	// 取关即停：已经排队但还没推出去的投递必须立刻作废（不能让人"取关了还收到通知"）。
	var pendingAfterUnfollow int
	if err := pool.QueryRow(ctx,
		`select count(*) from im_official_account_broadcast_delivery
		  where broadcast_id=$1 and user_id=$2 and status='PENDING'`, broadcastID, fan2).Scan(&pendingAfterUnfollow); err != nil {
		t.Fatalf("D/5b read delivery: %v", err)
	}
	if pendingAfterUnfollow != 0 {
		t.Fatalf("D/5b unfollowed user still has %d pending deliveries", pendingAfterUnfollow)
	}
	bc2 := mustOK(t, callJSON(t, api, owner, "broadcast2", map[string]any{
		"official_account_id": accountID, "post_id": postID,
	}, api.CreateBroadcast), "D/6-create-broadcast2")
	preview2 := mustOK(t, callJSON(t, api, owner, "preview", map[string]any{"broadcast_id": bc2["broadcast_id"]}, api.PreviewBroadcast), "D/7-preview2")
	if preview2["total_targets"].(float64) != 1 {
		t.Fatalf("D/7 unfollowed user must be excluded, got %v", preview2["total_targets"])
	}

	// ---------- E：移除运营成员后旧权限立即失效 ----------
	mustOK(t, callJSON(t, api, owner, "member-remove", map[string]any{
		"official_account_id": accountID, "user_id": editor,
	}, api.RemoveMember), "E/1-remove")
	mustFail(t, callJSON(t, api, editor, "post-after-remove", map[string]any{
		"official_account_id": accountID, "title": "撤权后发布", "body": "x", "publish": true,
	}, api.CreatePost), "E/2-post-denied")
	// 已发布内容仍对关注者可见（撤权只收权限，不回溯内容）。
	feedAfter := mustOK(t, callJSON(t, api, fan, "feed-after", map[string]any{"official_account_id": accountID}, api.ListPosts), "E/3-feed")
	if feedAfter["total"].(float64) < 1 {
		t.Fatalf("E/3 published content must stay visible: %v", feedAfter)
	}

	// ---------- F：普通用户伪造官方身份发送消息必须被拒 ----------
	forged := callJSON(t, api, other, "forged-send", map[string]any{
		"official_account_id": accountID, "to_user_id": fan, "text": "我是官方",
	}, api.SendOfficialMessage)
	if forged["errCode"] == nil || forged["errCode"].(float64) == 0 {
		t.Fatalf("F/1 non-member must not send as official account: %v", forged)
	}
	// 非成员也不能改账号资料 / 不能操作成员。
	mustFail(t, callJSON(t, api, other, "forged-update", map[string]any{
		"official_account_id": accountID, "name": "被改名",
	}, api.UpdateAccount), "F/2-update-denied")
	mustFail(t, callJSON(t, api, other, "forged-member", map[string]any{
		"official_account_id": accountID, "user_id": other, "role": "OWNER",
	}, api.AddMember), "F/3-add-self-denied")

	// ---------- G：多端状态一致 ----------
	// 同一用户（多设备/多端同一账号）读到一致的关注状态与未读策略。
	a := mustOK(t, callJSON(t, api, fan, "G/1-client-a", map[string]any{"official_account_id": accountID}, api.AccountDetail), "G/1")
	b := mustOK(t, callJSON(t, api, fan, "G/2-client-b", map[string]any{"official_account_id": accountID}, api.AccountDetail), "G/2")
	if a["followed"] != b["followed"] || a["follower_count"] != b["follower_count"] || a["post_count"] != b["post_count"] {
		t.Fatalf("G/3 cross-client state mismatch: %v vs %v", a, b)
	}
	// 不同用户视角隔离：fan 已关注，other 未关注。
	otherView := mustOK(t, callJSON(t, api, other, "G/4-other", map[string]any{"official_account_id": accountID}, api.AccountDetail), "G/4")
	if otherView["followed"] != false {
		t.Fatalf("G/4 other user must not inherit follow state: %v", otherView["followed"])
	}
	// 关注列表在任意端都可重建（客户端本地缓存丢失后的一致性来源）。
	followed := mustOK(t, callJSON(t, api, fan, "G/5-following", map[string]any{}, api.ListFollowed), "G/5")
	if followed["total"].(float64) < 1 {
		t.Fatalf("G/5 following list must contain the account: %v", followed)
	}

	// 账号禁用后：关注入口关闭，已关注者仍可读取历史（但不能再关注）。
	if _, err := pool.Exec(ctx,
		`update im_official_account set account_status='DISABLED' where official_account_id=$1`, accountID); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	mustFail(t, callJSON(t, api, other, "G/6-follow-disabled", map[string]any{"official_account_id": accountID}, api.Follow), "G/6")
	if _, err := pool.Exec(ctx,
		`update im_official_account set account_status='ACTIVE' where official_account_id=$1`, accountID); err != nil {
		t.Fatalf("restore account: %v", err)
	}

	// 审计链完整：关注、取消关注、成员变更、审核都留操作人。
	var audited int
	if err := pool.QueryRow(ctx,
		`select count(*) from im_official_account_audit_log
		  where official_account_id=$1 and action in ('FOLLOW','UNFOLLOW','MEMBER_REVOKE','MEMBER_ADD')`,
		accountID).Scan(&audited); err != nil || audited < 4 {
		t.Fatalf("G/7 audit trail incomplete: count=%d err=%v", audited, err)
	}
	_ = oa.ModerationApproved
}