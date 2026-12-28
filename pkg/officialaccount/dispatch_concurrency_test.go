package officialaccount

// 本文件针对「广播投递领取」的并发安全做真库回归。
//
// 背景：DrainBroadcast 的注释声称「先领取（attempts+1）再推送，同一行不会被并发推送两次」，
// 但原实现领取时只 `attempts+1`、状态仍是 PENDING，因此第二个 worker（cron 与 API 内联投递并发、
// 或多实例 cron）会再次领到同一批用户并重复推送。用户明确要求「不能因广播任务重试产生重复通知」，
// 所以这里用真实 PostgreSQL 固化该不变量。
//
// 运行：
//   $env:AIM_TEST_DSN="postgres://postgres:postgres@127.0.0.1:55433/aim_team_test?sslmode=disable"
//   go test ./pkg/officialaccount -run TestClaimDeliveryBatch -count=1 -v

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"

	"github.com/jackc/pgx/v5/pgxpool"
)

func openDispatchTestDB(t *testing.T) *pg.DB {
	t.Helper()
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping dispatch concurrency test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping test db: %v", err)
	}
	t.Cleanup(pool.Close)
	return &pg.DB{Pool: pool}
}

// seedBroadcast 造一条账号 + 内容 + 广播，并插入 n 条 PENDING 投递，返回广播 ID 与清理函数。
func seedBroadcast(t *testing.T, db *pg.DB, n int) (string, func()) {
	t.Helper()
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	accID := fmt.Sprintf("oa_cq_%d", suffix)
	postID := fmt.Sprintf("po_cq_%d", suffix)
	bcID := fmt.Sprintf("bc_cq_%d", suffix)
	cleanup := func() {
		_, _ = db.Pool.Exec(context.Background(),
			`delete from im_official_account where official_account_id = $1`, accID)
	}
	if _, err := db.Pool.Exec(ctx,
		`insert into im_official_account (official_account_id, username, name, account_status)
		 values ($1, $2, $3, 'ACTIVE')
		 on conflict (official_account_id) do nothing`,
		accID, fmt.Sprintf("cq_%d", suffix), "并发领取测试号"); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := db.Pool.Exec(ctx,
		`insert into im_official_account_post (post_id, official_account_id, title, status)
		 values ($1, $2, '并发领取测试内容', 'PUBLISHED')
		 on conflict (post_id) do nothing`, postID, accID); err != nil {
		cleanup()
		t.Fatalf("seed post: %v", err)
	}
	if _, err := db.Pool.Exec(ctx,
		`insert into im_official_account_broadcast (broadcast_id, official_account_id, post_id, status)
		 values ($1, $2, $3, 'RUNNING')
		 on conflict (broadcast_id) do nothing`, bcID, accID, postID); err != nil {
		cleanup()
		t.Fatalf("seed broadcast: %v", err)
	}
	if _, err := db.Pool.Exec(ctx,
		`insert into im_official_account_broadcast_delivery (broadcast_id, official_account_id, user_id, status)
		 select $1, $2, 'u_cq_' || g, 'PENDING' from generate_series(1, $3) g
		 on conflict (broadcast_id, user_id) do nothing`, bcID, accID, n); err != nil {
		cleanup()
		t.Fatalf("seed deliveries: %v", err)
	}
	return bcID, cleanup
}

// TestClaimDeliveryBatchNoDoubleClaim 断言：同一批待投递不会被两个 worker 同时领走。
//
// 该用例在修复前必现失败（两次领取返回完全相同的用户），修复后两次领取必须互不相交。
func TestClaimDeliveryBatchNoDoubleClaim(t *testing.T) {
	db := openDispatchTestDB(t)
	ctx := context.Background()
	const total, batch = 40, 10
	bcID, cleanup := seedBroadcast(t, db, total)
	defer cleanup()

	first, err := claimDeliveryBatch(ctx, db, bcID, batch, 3)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	second, err := claimDeliveryBatch(ctx, db, bcID, batch, 3)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if len(first) != batch || len(second) != batch {
		t.Fatalf("claim sizes = %d/%d, want %d/%d", len(first), len(second), batch, batch)
	}
	seen := make(map[string]int, len(first)+len(second))
	for _, u := range append(append([]string{}, first...), second...) {
		seen[u]++
	}
	for u, c := range seen {
		if c > 1 {
			t.Fatalf("user %s claimed %d times: in-flight deliveries must be exclusive", u, c)
		}
	}

	// 领取后必须落为在途状态，而不是继续停留在 PENDING（否则第三、第四个 worker 还会重复领）。
	var stillPending int
	if err := db.Pool.QueryRow(ctx,
		`select count(*) from im_official_account_broadcast_delivery
		  where broadcast_id = $1 and status = 'PENDING'`, bcID).Scan(&stillPending); err != nil {
		t.Fatalf("count pending: %v", err)
	}
	if stillPending != total-2*batch {
		t.Fatalf("pending after two claims = %d, want %d", stillPending, total-2*batch)
	}
}