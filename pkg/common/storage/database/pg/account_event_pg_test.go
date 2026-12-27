package pg

import (
	"context"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/accountnotify"
)

// TestAccountEventStoreClaim 用真实 PostgreSQL 校验台账幂等语义（不是内存 mock）。
//
// 需要 AIM_TEST_DSN 指向一个已经执行过迁移的测试库，未提供时跳过：
//
//	AIM_TEST_DSN="postgres://postgres:postgres@127.0.0.1:55433/aim_team_test?sslmode=disable" \
//	  go test ./pkg/common/storage/database/pg -run TestAccountEventStore -v
func TestAccountEventStoreClaim(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping account event store integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	store := NewAccountEventStore(db)
	ev := accountnotify.Event{
		EventID:    "itest:" + time.Now().Format("20060102150405.000000"),
		Type:       accountnotify.EventNewDeviceLogin,
		UserID:     "u_itest",
		AccountID:  "acc_itest",
		DeviceID:   "dev_itest",
		Source:     accountnotify.SourceAuthLogin,
		OccurredAt: time.Now(),
		Metadata:   map[string]string{"platform": "android"},
	}
	defer func() {
		_, _ = db.conn(ctx).Exec(ctx, `delete from im_account_event where user_id = 'u_itest'`)
	}()

	// 1) 首次认领成功
	if ok, err := store.Claim(ctx, ev); err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	// 2) 重复投递被拒绝（pending）
	if ok, err := store.Claim(ctx, ev); err != nil || ok {
		t.Fatalf("duplicate claim(pending): ok=%v err=%v", ok, err)
	}
	// 3) 投递成功后不可能被重新认领
	if err := store.MarkSent(ctx, ev.EventID, "client-1", "server-1"); err != nil {
		t.Fatalf("mark sent: %v", err)
	}
	if ok, _ := store.Claim(ctx, ev); ok {
		t.Fatal("claim after sent should be rejected")
	}
	// 4) 失败后允许安全重试
	if err := store.MarkFailed(ctx, ev.EventID, "msg rpc unavailable"); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if ok, err := store.Claim(ctx, ev); err != nil || !ok {
		t.Fatalf("re-claim after failed: ok=%v err=%v", ok, err)
	}
	// 5) 重试扫描只捞冷却过的 failed，刚重试的 pending 不在其中
	if err := store.MarkFailed(ctx, ev.EventID, "still down"); err != nil {
		t.Fatalf("mark failed again: %v", err)
	}
	if _, err := db.conn(ctx).Exec(ctx,
		`update im_account_event set updated_at = now() - interval '5 minutes' where event_id = $1`, ev.EventID); err != nil {
		t.Fatalf("age row: %v", err)
	}
	events, err := store.Retryable(ctx, 10)
	if err != nil {
		t.Fatalf("retryable: %v", err)
	}
	found := false
	for _, e := range events {
		if e.EventID == ev.EventID {
			found = true
			if e.Type != ev.Type || e.UserID != ev.UserID || e.Metadata["platform"] != "android" {
				t.Fatalf("rebuilt event mismatch: %+v", e)
			}
		}
	}
	if !found {
		t.Fatalf("failed event not returned by Retryable: %+v", events)
	}
}

// TestAimTeamAccountSeeded 校验 0031 迁移真的种下了官方系统账号，且字段符合设计。
func TestAimTeamAccountSeeded(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping aim team seed test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var nickname, userName, ex string
	var level int
	if err := db.conn(ctx).QueryRow(ctx,
		`select nickname, user_name, app_manager_level, ex from im_user where user_id = 'u_aim_team'`).
		Scan(&nickname, &userName, &level, &ex); err != nil {
		t.Fatalf("query aim team: %v", err)
	}
	if nickname != "AIM 团队" || userName != "aim_team" || level != 3 {
		t.Fatalf("unexpected seed: nickname=%q user_name=%q level=%d", nickname, userName, level)
	}
	if ex == "" {
		t.Fatal("ex should carry system account metadata")
	}
}
