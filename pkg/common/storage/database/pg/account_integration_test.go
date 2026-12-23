package pg_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
)

func TestAccountStore_DisableEnableAndAudit(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := pg.NewAccountStore(db)
	uid := fmt.Sprintf("it_account_%d", time.Now().UnixNano())
	deviceID := "dev-" + uid
	session1, session2 := "sess1-"+uid, "sess2-"+uid
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(ctx, `DELETE FROM im_user_ban_record WHERE user_id=$1`, uid)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM auth_refresh_token WHERE user_id=$1`, uid)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM auth_session WHERE user_id=$1`, uid)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM im_device WHERE user_id=$1`, uid)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM im_user WHERE user_id=$1`, uid)
	})
	if _, err := db.Pool.Exec(ctx, `INSERT INTO im_user(user_id, nickname) VALUES($1,$2)`, uid, "it-user"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	now := time.Now()
	// 写入设备/会话/Refresh，验证旧 Token 载体都会被撤销。
	if _, err := db.Pool.Exec(ctx, `INSERT INTO im_device(id,user_id,device_id,device_type,device_name,platform,status)
		VALUES($1,$2,$3,'android','Pixel','android','active')`, "id-"+deviceID, uid, deviceID); err != nil {
		t.Fatalf("insert device: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO auth_session(id,user_id,device_id,platform,status,expires_at)
		VALUES($1,$2,$3,'android','active',$4),($5,$2,$3,'android','active',$4)`,
		session1, uid, deviceID, now.Add(time.Hour), session2); err != nil {
		t.Fatalf("insert sessions: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO auth_refresh_token(id,session_id,user_id,device_id,token_hash,expires_at)
		VALUES($1,$2,$3,$4,$5,$6)`, "rt-"+uid, session1, uid, deviceID, "hash-"+uid, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("insert refresh: %v", err)
	}

	// 并发禁用：仅一次 changed=true，只产生一条 active 封禁记录。
	var wg sync.WaitGroup
	results := make([]*pg.AccountOperationResult, 2)
	errsOut := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errsOut[i] = store.DisableUser(ctx, pg.DisableUserParams{
				UserID: uid, OperatorAdminID: "admin-it", Reason: "spam",
				BanType: model.BanTypePermanent, RequestID: fmt.Sprintf("req-%s-%d", uid, i),
				Source: "integration_test", Now: now,
			})
		}(i)
	}
	wg.Wait()
	changedCount := 0
	for i := 0; i < 2; i++ {
		if errsOut[i] != nil {
			t.Fatalf("concurrent disable %d: %v", i, errsOut[i])
		}
		if results[i] == nil || results[i].Record == nil {
			t.Fatalf("concurrent disable %d missing record", i)
		}
		if results[i].Changed {
			changedCount++
		}
	}
	if changedCount != 1 {
		t.Fatalf("concurrent disable changed count=%d want 1", changedCount)
	}
	acc, err := store.GetAccountStatus(ctx, uid)
	if err != nil || acc.Status != model.AccountStatusDisabled || acc.Reason != "spam" || acc.DisabledBy != "admin-it" || acc.DisabledUntil != nil {
		t.Fatalf("disabled account mismatch: %+v err=%v", acc, err)
	}

	// 同 request_id 幂等重试返回同一条记录。
	first, err := store.DisableUser(ctx, pg.DisableUserParams{
		UserID: uid, OperatorAdminID: "admin-it", Reason: "spam",
		BanType: model.BanTypePermanent, RequestID: "idem-" + uid, Source: "integration_test", Now: now,
	})
	if err != nil || first.Changed {
		t.Fatalf("fresh disable after active should not change: res=%+v err=%v", first, err)
	}
	// 已处于有效禁用状态时，新请求不重复写封禁历史，直接返回现有 active 记录。
	if first.Record != nil && first.Record.ID != results[0].Record.ID && first.Record.ID != results[1].Record.ID {
		t.Fatalf("already-disabled disable must return active record, got %s", first.Record.ID)
	}

	// 会话与 Refresh 全部撤销。
	ids, err := store.RevokeAllUserSessions(ctx, uid, "account_disabled", now)
	if err != nil {
		t.Fatalf("revoke sessions: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("revoked ids=%v want 2", ids)
	}
	var activeSessions, activeRefresh int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM auth_session WHERE user_id=$1 AND status='active'`, uid).Scan(&activeSessions); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM auth_refresh_token WHERE user_id=$1 AND revoked_at IS NULL`, uid).Scan(&activeRefresh); err != nil {
		t.Fatal(err)
	}
	if activeSessions != 0 || activeRefresh != 0 {
		t.Fatalf("sessions active=%d refresh active=%d, want 0/0", activeSessions, activeRefresh)
	}

	// 管理员会话列表不得暴露 token/hash 字段（结构体仅包含设备与会话元信息）。
	total, sessions, err := store.ListUserSessions(ctx, uid, 1, 20)
	if err != nil || total != 2 || len(sessions) != 2 {
		t.Fatalf("list sessions total=%d len=%d err=%v", total, len(sessions), err)
	}
	if sessions[0].SessionStatus != "revoked" || sessions[0].RevokeReason != "account_disabled" {
		t.Fatalf("session view mismatch: %+v", sessions[0])
	}

	// 恢复：active 记录变 revoked，并写 enable 审计记录，账号状态回 normal。
	en, err := store.EnableUser(ctx, uid, "admin-it", "appeal approved", "enable-"+uid, now.Add(time.Minute))
	if err != nil || !en.Changed || en.Record == nil || en.Record.OperationType != model.BanOperationEnable {
		t.Fatalf("enable: %+v err=%v", en, err)
	}
	acc, _ = store.GetAccountStatus(ctx, uid)
	if acc.Status != model.AccountStatusNormal || acc.Reason != "" || acc.DisabledUntil != nil {
		t.Fatalf("restored account mismatch: %+v", acc)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE im_user_ban_record SET operation_result='success' WHERE operation_id=$1`, en.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListBanRecords(ctx, model.BanRecordFilter{UserID: uid, Page: 1, PageSize: 10, Order: "asc"})
	if err != nil {
		t.Fatalf("list records: %v", err)
	}
	if page.Total != 2 {
		t.Fatalf("ban records total=%d want 2", page.Total)
	}
	if page.Items[0].OperationType != model.BanOperationDisable || page.Items[0].Status != model.BanStatusRevoked ||
		page.Items[0].ReleasedBy != "admin-it" || page.Items[0].ReleaseReason != "appeal approved" || page.Items[0].ReleasedAt == nil {
		t.Fatalf("disable record release metadata mismatch: %+v", page.Items[0])
	}
	if page.Items[1].OperationType != model.BanOperationEnable || page.Items[1].BeforeStatus != model.AccountStatusDisabled || page.Items[1].AfterStatus != model.AccountStatusNormal {
		t.Fatalf("enable record mismatch: %+v", page.Items[1])
	}
	// 重复恢复幂等。
	again, err := store.EnableUser(ctx, uid, "admin-it", "again", "enable2-"+uid, now.Add(2*time.Minute))
	if err != nil || again.Changed {
		t.Fatalf("re-enable should be no-op: %+v err=%v", again, err)
	}
}

func TestAccountStore_TemporaryBanExpiryAndManualEnable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := pg.NewAccountStore(db)
	uid := fmt.Sprintf("it_temp_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(ctx, `DELETE FROM im_user_ban_record WHERE user_id=$1`, uid)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM im_user WHERE user_id=$1`, uid)
	})
	if _, err := db.Pool.Exec(ctx, `INSERT INTO im_user(user_id, nickname) VALUES($1,$2)`, uid, "it-temp"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	now := time.Now()
	exp := now.Add(2 * time.Second)
	res, err := store.DisableUser(ctx, pg.DisableUserParams{
		UserID: uid, OperatorAdminID: "admin-it", Reason: "temporary spam",
		BanType: model.BanTypeTemporary, ExpireAt: &exp, RequestID: "temp-" + uid, Now: now,
	})
	if err != nil || !res.Changed || res.Record.BanType != model.BanTypeTemporary || res.Record.ExpireAt == nil {
		t.Fatalf("temp disable: %+v err=%v", res, err)
	}
	// 到期前 effective disabled，到期后 effective normal。
	acc, _ := store.GetAccountStatus(ctx, uid)
	if acc.EffectiveStatus(exp.Add(-time.Second)) != model.AccountStatusDisabled {
		t.Fatalf("before expiry must be disabled")
	}
	if acc.EffectiveStatus(exp.Add(time.Second)) != model.AccountStatusNormal {
		t.Fatalf("after expiry must be effective normal")
	}
	// 定时收敛：DB 状态归 normal、记录置 expired、写 auto_expire 审计。
	restored, err := store.ExpireUserBans(ctx, 100, exp.Add(time.Second))
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	found := false
	for _, id := range restored {
		if id == uid {
			found = true
		}
	}
	if !found {
		t.Fatalf("uid not restored in %v", restored)
	}
	acc, _ = store.GetAccountStatus(ctx, uid)
	if acc.Status != model.AccountStatusNormal || acc.DisabledUntil != nil {
		t.Fatalf("db status not converged: %+v", acc)
	}
	page, _ := store.ListBanRecords(ctx, model.BanRecordFilter{UserID: uid, Page: 1, PageSize: 10, Order: "desc"})
	if page.Total != 2 || page.Items[0].OperationType != model.BanOperationAutoExpire || page.Items[0].Status != model.BanStatusExpired {
		t.Fatalf("auto expire audit mismatch: %+v", page.Items)
	}
	if page.Items[1].Status != model.BanStatusExpired {
		t.Fatalf("original ban record status=%s want expired", page.Items[1].Status)
	}
	// 无权限再删除用户（deleted）时拒绝禁用。
	if _, err := db.Pool.Exec(ctx, `UPDATE im_user SET account_status=2 WHERE user_id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DisableUser(ctx, pg.DisableUserParams{
		UserID: uid, OperatorAdminID: "admin-it", Reason: "again",
		BanType: model.BanTypePermanent, RequestID: "deleted-" + uid, Now: time.Now(),
	}); !errors.Is(err, model.ErrAccountDeleted) {
		t.Fatalf("deleted account disable err=%v want ErrAccountDeleted", err)
	}
}
