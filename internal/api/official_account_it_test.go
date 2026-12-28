package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
	oa "aim/aim-server/pkg/officialaccount"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 这是官方账号平台的服务端集成测试：真实 PostgreSQL、真实 SQL、真实 handler。
// 只在显式提供 AIM_TEST_DSN 时运行，绝不会连生产库。
//
//	AIM_TEST_DSN="postgres://postgres:postgres@127.0.0.1:55433/aim_team_test?sslmode=disable" \
//	  go test ./internal/api -run TestOfficialAccount -v
func newOfficialTestAPI(t *testing.T) (*OfficialAccountApi, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping official account integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	db := &pg.DB{Pool: pool}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &OfficialAccountApi{db: db}, pool
}

func callJSON(t *testing.T, api *OfficialAccountApi, uid, method string, body any, handler func(*gin.Context)) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	raw, _ := json.Marshal(body)
	c.Request = httptest.NewRequest("POST", "/"+method, bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	if uid != "" {
		c.Set(constant.OpUserID, uid)
	}
	handler(c)
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: decode response %q: %v", method, rec.Body.String(), err)
	}
	return resp
}

func mustOK(t *testing.T, resp map[string]any, method string) map[string]any {
	t.Helper()
	if code, _ := resp["errCode"].(float64); code != 0 {
		t.Fatalf("%s failed: %v", method, resp)
	}
	data, _ := resp["data"].(map[string]any)
	return data
}

func mustFail(t *testing.T, resp map[string]any, method string) {
	t.Helper()
	if code, _ := resp["errCode"].(float64); code == 0 {
		t.Fatalf("%s should fail but succeeded: %v", method, resp)
	}
}

func seedUser(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`insert into im_user (user_id, nickname) values ($1,$2)
		 on conflict (user_id) do nothing`, userID, "test-"+userID); err != nil {
		t.Fatalf("seed user %s: %v", userID, err)
	}
}

func cleanupAccount(t *testing.T, pool *pgxpool.Pool, accountID string, users ...string) {
	t.Helper()
	ctx := context.Background()
	_, _ = pool.Exec(ctx, `delete from im_official_account where official_account_id=$1`, accountID)
	if len(users) > 0 {
		_, _ = pool.Exec(ctx, `delete from im_user where user_id = any($1)`, users)
	}
}

func TestOfficialAccountLifecycle(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_test_owner"
	member := "u_official_test_editor"
	fan := "u_official_test_fan"
	stranger := "u_official_test_stranger"
	seedUser(t, pool, owner)
	seedUser(t, pool, member)
	seedUser(t, pool, fan)
	seedUser(t, pool, stranger)
	t.Cleanup(func() {
		cleanupAccount(t, pool, testAccountID, owner, member, fan, stranger)
	})

	// 1) 创建账号：creator 成为 OWNER。
	username := "tz" + time.Now().Format("150405")
	data := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": username, "name": "测试企业", "category": "BUSINESS",
		"owner_type": "BUSINESS", "owner_name": "测试企业",
	}, api.CreateAccount), "create")
	testAccountID, _ = data["official_account_id"].(string)
	if testAccountID == "" {
		t.Fatal("create returned empty account id")
	}

	// 2) 关注幂等：重复关注只保留一条关系、计数不变。
	first := mustOK(t, callJSON(t, api, fan, "follow", map[string]any{"official_account_id": testAccountID}, api.Follow), "follow#1")
	second := mustOK(t, callJSON(t, api, fan, "follow", map[string]any{"official_account_id": testAccountID}, api.Follow), "follow#2")
	if first["follower_count"].(float64) != second["follower_count"].(float64) {
		t.Fatalf("follow is not idempotent: %v vs %v", first, second)
	}
	var relations int
	if err := pool.QueryRow(ctx,
		`select count(*) from im_official_account_follower where official_account_id=$1 and user_id=$2`,
		testAccountID, fan).Scan(&relations); err != nil || relations != 1 {
		t.Fatalf("follower rows = %d, err = %v", relations, err)
	}

	// 3) 非成员不能发布内容（越权拦截）。
	mustFail(t, callJSON(t, api, stranger, "post", map[string]any{
		"official_account_id": testAccountID, "title": "hack", "body": "x", "publish": true,
	}, api.CreatePost), "post-by-stranger")

	// 4) Owner 添加 Editor，Editor 可发布，但不能管理成员。
	mustOK(t, callJSON(t, api, owner, "member", map[string]any{
		"official_account_id": testAccountID, "user_id": member, "role": "EDITOR",
	}, api.AddMember), "add-member")
	mustFail(t, callJSON(t, api, member, "member", map[string]any{
		"official_account_id": testAccountID, "user_id": stranger, "role": "ANALYST",
	}, api.AddMember), "editor-add-member")

	postData := mustOK(t, callJSON(t, api, member, "post", map[string]any{
		"official_account_id": testAccountID, "title": "产品更新", "body": "正文",
		"content_type": "ANNOUNCEMENT", "publish": true,
	}, api.CreatePost), "create-post")
	postID, _ := postData["post_id"].(string)
	if postID == "" {
		t.Fatal("post id empty")
	}

	// 5) 广播受众过滤：只投递给「允许 announcement」的关注者。
	// 企业账号默认没有 broadcast 能力（需平台审核放开），这里模拟平台开通能力，
	// 用来验证「类别 ≠ 权限」：能力开关独立于 category。
	if _, err := pool.Exec(ctx,
		`update im_official_account
		    set capabilities = capabilities || '{"broadcast":true}'::jsonb
		  where official_account_id=$1`, testAccountID); err != nil {
		t.Fatalf("grant broadcast capability: %v", err)
	}
	mustOK(t, callJSON(t, api, fan, "notify", map[string]any{
		"official_account_id": testAccountID, "policy": map[string]bool{"marketing": false, "post": false},
	}, api.UpdateNotifyPolicy), "notify-policy")
	bcData := mustOK(t, callJSON(t, api, owner, "broadcast", map[string]any{
		"official_account_id": testAccountID, "post_id": postID,
	}, api.CreateBroadcast), "create-broadcast")
	broadcastID, _ := bcData["broadcast_id"].(string)
	preview := mustOK(t, callJSON(t, api, owner, "preview", map[string]any{"broadcast_id": broadcastID}, api.PreviewBroadcast), "preview")
	if preview["total_targets"].(float64) != 1 {
		t.Fatalf("announcement must reach the follower even with post/marketing off, got %v", preview)
	}
	// 广播改为「投递台账 + 收敛」：start 只落 PENDING 台账，真正推送由 cron 收敛。
	// 测试环境无推送配置（notifier 为 nil），因此这里断言的是台账正确性与幂等性。
	started := mustOK(t, callJSON(t, api, owner, "start", map[string]any{"broadcast_id": broadcastID}, api.StartBroadcast), "start")
	if started["queued"].(float64) != 1 {
		t.Fatalf("broadcast must queue exactly one delivery, got %v", started)
	}
	if started["push_enabled"].(bool) {
		t.Fatalf("push must be reported disabled in test env: %v", started)
	}
	// 重试幂等：重复 start 不新增投递记录。
	mustOK(t, callJSON(t, api, owner, "start", map[string]any{"broadcast_id": broadcastID}, api.StartBroadcast), "start-again")
	var deliveries int
	if err := pool.QueryRow(ctx,
		`select count(*) from im_official_account_broadcast_delivery where broadcast_id=$1`, broadcastID).Scan(&deliveries); err != nil || deliveries != 1 {
		t.Fatalf("deliveries=%d err=%v", deliveries, err)
	}
	var deliveryStatus string
	if err := pool.QueryRow(ctx,
		`select status from im_official_account_broadcast_delivery where broadcast_id=$1`, broadcastID).Scan(&deliveryStatus); err != nil {
		t.Fatalf("read delivery status: %v", err)
	}
	if deliveryStatus != oa.DeliveryPending {
		t.Fatalf("delivery should stay PENDING without notifier, got %s", deliveryStatus)
	}

	// 6) 撤销成员后立即失去发布权限。
	mustOK(t, callJSON(t, api, owner, "member", map[string]any{
		"official_account_id": testAccountID, "user_id": member,
	}, api.RemoveMember), "remove-member")
	mustFail(t, callJSON(t, api, member, "post", map[string]any{
		"official_account_id": testAccountID, "title": "离职后仍发布", "body": "x", "publish": true,
	}, api.CreatePost), "post-after-revoke")

	// 7) 非 Owner 不能转让所有权。
	mustFail(t, callJSON(t, api, fan, "transfer", map[string]any{
		"official_account_id": testAccountID, "new_owner_user_id": fan,
	}, api.TransferOwner), "transfer-by-fan")

	// 8) 停用账号后禁止运营（平台能力由 owner 模拟管理员动作语义，这里直接改库验证判权）。
	if _, err := pool.Exec(ctx, `update im_official_account set account_status='DISABLED' where official_account_id=$1`, testAccountID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	mustFail(t, callJSON(t, api, owner, "post", map[string]any{
		"official_account_id": testAccountID, "title": "停用后发布", "body": "x", "publish": true,
	}, api.CreatePost), "post-when-disabled")

	// 9) 审计日志必须记录实际操作人。
	var actor string
	if err := pool.QueryRow(ctx,
		`select actor_user_id from im_official_account_audit_log
		  where official_account_id=$1 and action='MEMBER_REVOKE' order by created_at desc limit 1`,
		testAccountID).Scan(&actor); err != nil || actor != owner {
		t.Fatalf("audit actor=%q err=%v", actor, err)
	}
}

var testAccountID string

func TestOfficialAccountVerificationStateMachine(t *testing.T) {
	api, pool := newOfficialTestAPI(t)
	ctx := context.Background()
	owner := "u_official_test_verify"
	seedUser(t, pool, owner)
	username := "vf" + time.Now().Format("150405")
	data := mustOK(t, callJSON(t, api, owner, "create", map[string]any{
		"username": username, "name": "认证测试", "category": "MEDIA", "owner_type": "BUSINESS",
	}, api.CreateAccount), "create")
	accountID, _ := data["official_account_id"].(string)
	t.Cleanup(func() { cleanupAccount(t, pool, accountID, owner) })

	mustOK(t, callJSON(t, api, owner, "apply", map[string]any{
		"official_account_id": accountID, "legal_name": "认证测试有限公司", "contact_name": "张三",
	}, api.ApplyVerification), "apply")
	// 重复申请：PENDING → PENDING 非法
	mustFail(t, callJSON(t, api, owner, "apply", map[string]any{
		"official_account_id": accountID, "legal_name": "认证测试有限公司", "contact_name": "张三",
	}, api.ApplyVerification), "apply-twice")
	var status string
	if err := pool.QueryRow(ctx, `select verification_status from im_official_account where official_account_id=$1`, accountID).Scan(&status); err != nil || status != string(oa.VerifyPending) {
		t.Fatalf("status=%s err=%v", status, err)
	}
}