package pg

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// openDSN 用裸 DSN 建立连接池，避免测试依赖完整配置结构。
func openDSN(ctx context.Context, dsn string) (*DB, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

// TestMigrateEmptyDatabase 校验「从完全空的数据库执行全部迁移」这条路径。
//
// 只在显式提供 AIM_TEST_DSN 时运行（默认跳过，避免 CI/本地误连真实库）：
//
//	docker exec aim-postgres createdb -U aim aim_restructure_test
//	AIM_TEST_DSN="postgres://aim:...@127.0.0.1:15432/aim_restructure_test?sslmode=disable" go test ./pkg/common/storage/database/pg -run TestMigrateEmptyDatabase -v
//
// 断言：
//  1. 全部迁移脚本可以按版本顺序在空库上执行成功（不依赖任何历史数据或手工前置步骤）；
//  2. 关键结构改造真的落地：6 张表没有 id 列、撤回独立成表、im_message 没有 revoke 列、
//     im_user 有 aim_id 唯一索引、外键列类型统一为 text；
//  3. 迁移可重复执行（第二次 Migrate 只做版本校验，不重放 DDL）。
func TestMigrateEmptyDatabase(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping empty-database migration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("second migrate (idempotent): %v", err)
	}

	tables := []string{
		"im_user", "im_group", "im_conversation", "im_message", "im_message_revoke",
		"im_message_reaction", "im_friend", "friend_request", "group_request", "user_command",
		"rtc_reconcile_anomaly", "im_sticker_pack", "im_sticker_sticker", "seq_conversation",
		"msg_idempotency", "im_group_id_retired", "schema_migrations",
	}
	for _, tbl := range tables {
		var exists bool
		if err := db.Pool.QueryRow(ctx,
			`select exists(select 1 from information_schema.tables where table_schema='public' and table_name=$1)`,
			tbl).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if !exists {
			t.Fatalf("table %s missing after migrate", tbl)
		}
	}

	droppedIDTables := []string{"im_friend", "friend_request", "group_request", "user_command", "im_message_reaction", "rtc_reconcile_anomaly"}
	for _, tbl := range droppedIDTables {
		var n int
		if err := db.Pool.QueryRow(ctx,
			`select count(*) from information_schema.columns where table_schema='public' and table_name=$1 and column_name='id'`,
			tbl).Scan(&n); err != nil {
			t.Fatalf("check id column of %s: %v", tbl, err)
		}
		if n != 0 {
			t.Fatalf("table %s still has redundant id column", tbl)
		}
	}

	var revokeCol int
	if err := db.Pool.QueryRow(ctx,
		`select count(*) from information_schema.columns where table_schema='public' and table_name='im_message' and column_name='revoke'`,
	).Scan(&revokeCol); err != nil {
		t.Fatalf("check im_message.revoke: %v", err)
	}
	if revokeCol != 0 {
		t.Fatalf("im_message.revoke column still exists; revoke must live in im_message_revoke")
	}

	// 外键列类型统一为 text：只要有任何一列不是 text 就失败。
	var nonText int
	if err := db.Pool.QueryRow(ctx, `
		select count(*) from information_schema.columns
		 where table_schema='public'
		   and data_type <> 'text'
		   and table_name in ('im_message_reaction','im_sticker_user_pack','im_sticker_favorite',
		                      'im_sticker_recent','im_sticker_custom_asset','im_sticker_sticker')
		   and column_name in ('message_id','conversation_id','user_id','asset_id','pack_id','sticker_id','owner_user_id')
	`).Scan(&nonText); err != nil {
		t.Fatalf("check column types: %v", err)
	}
	if nonText != 0 {
		t.Fatalf("%d id columns are still not text", nonText)
	}

	// D2 → 用户名字段：im_user.user_name 必须是 varchar(32)，且有大小写不敏感的表达式唯一索引。
	var userNameType string
	var userNameLen int
	if err := db.Pool.QueryRow(ctx,
		`select data_type, character_maximum_length from information_schema.columns
		  where table_schema='public' and table_name='im_user' and column_name='user_name'`,
	).Scan(&userNameType, &userNameLen); err != nil {
		t.Fatalf("check user_name column: %v", err)
	}
	if userNameType != "character varying" || userNameLen != 32 {
		t.Fatalf("im_user.user_name = %s(%d), want character varying(32)", userNameType, userNameLen)
	}

	var userNameIdx string
	if err := db.Pool.QueryRow(ctx,
		`select coalesce(pg_get_indexdef(oid),'') from pg_class where relkind='i' and relname='uk_im_user_user_name'`,
	).Scan(&userNameIdx); err != nil {
		t.Fatalf("check uk_im_user_user_name: %v", err)
	}
	if !strings.Contains(strings.ToLower(userNameIdx), "lower(") || !strings.Contains(strings.ToLower(userNameIdx), "user_name") || !strings.Contains(strings.ToLower(userNameIdx), "where") {
		t.Fatalf("唯一索引必须建立在 lower(user_name) 上，实际：%s", userNameIdx)
	}

	// aim_id 相关对象必须全部消失（列、序列、退役表）
	var aimIDLeft int
	if err := db.Pool.QueryRow(ctx, `
		select (select count(*) from information_schema.columns
		         where table_schema='public' and table_name='im_user' and column_name='aim_id')
		     + (select count(*) from pg_class where relname in ('seq_aim_id','aim_id_retired'))`,
	).Scan(&aimIDLeft); err != nil {
		t.Fatalf("check aim_id leftovers: %v", err)
	}
	if aimIDLeft != 0 {
		t.Fatalf("aim_id 相关对象未清理干净，剩余 %d 个", aimIDLeft)
	}

	// D3：Reaction 必须有真实外键（message/user），sticker 用户侧必须有外键。
	fkWant := []string{
		"fk_reaction_message", "fk_reaction_user",
		"fk_sticker_favorite_user", "fk_sticker_favorite_pack",
		"fk_sticker_user_pack_user", "fk_sticker_recent_user",
		"fk_sticker_recent_pack", "fk_sticker_custom_asset_owner",
	}
	for _, name := range fkWant {
		var ok bool
		if err := db.Pool.QueryRow(ctx,
			`select exists(select 1 from pg_constraint where conname=$1 and contype='f')`, name).Scan(&ok); err != nil {
			t.Fatalf("check fk %s: %v", name, err)
		}
		if !ok {
			t.Fatalf("外键 %s 缺失", name)
		}
	}

	// D4：群组软删除列存在，且 im_group_id_retired 台账存在。
	for _, col := range []string{"deleted_at", "deleted_by", "delete_reason"} {
		var n int
		if err := db.Pool.QueryRow(ctx,
			`select count(*) from information_schema.columns where table_schema='public' and table_name='im_group' and column_name=$1`,
			col).Scan(&n); err != nil {
			t.Fatalf("check im_group.%s: %v", col, err)
		}
		if n != 1 {
			t.Fatalf("im_group.%s 缺失", col)
		}
	}

	// 表数量与迁移版本数量作为结构基线，写入测试报告。
	var tableCount, versionCount int
	if err := db.Pool.QueryRow(ctx,
		`select count(*) from information_schema.tables where table_schema='public'`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) from schema_migrations`).Scan(&versionCount); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	t.Logf("empty-database migrate OK: tables=%d migrations=%d", tableCount, versionCount)
}
