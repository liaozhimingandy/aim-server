package pg_test

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
)

// 该测试必须连接真实 PostgreSQL 19 实例：
//
//	AIM_PG_DSN=postgres://aim:aim123@127.0.0.1:15432/aim?sslmode=disable go test ./pkg/common/storage/database/pg -v
// testPostgresConfig 把 DSN 拆成连接池配置，供集成测试使用。
func testPostgresConfig(dsn string) config.Postgres {
	u, err := url.Parse(dsn)
	if err != nil {
		panic(err)
	}
	port, _ := strconv.Atoi(u.Port())
	pwd, _ := u.User.Password()
	cfg := config.Postgres{
		Enable:          true,
		Host:            u.Hostname(),
		Port:            port,
		Database:        strings.TrimPrefix(u.Path, "/"),
		Password:        pwd,
		SSLMode:         u.Query().Get("sslmode"),
		MaxOpenConns:    8,
		MaxIdleConns:    2,
		ConnMaxLifeTime: 30,
	}
	if u.User != nil {
		cfg.Username = u.User.Username()
	}
	return cfg
}

func openTestDB(t *testing.T) *pg.DB {
	t.Helper()
	dsn := os.Getenv("AIM_PG_DSN")
	if dsn == "" {
		t.Skip("AIM_PG_DSN not set, skip real PostgreSQL integration test")
	}
	db, err := pg.Open(context.Background(), testPostgresConfig(dsn))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(db.Close)
	version, err := db.ServerVersion(context.Background())
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if len(version) < 3 || version[:3] != "19." {
		t.Fatalf("server_version=%q, want 19.x", version)
	}
	return db
}

func truncate(t *testing.T, db *pg.DB, tables ...string) {
	t.Helper()
	for _, tb := range tables {
		// cascade：迁移 0030 之后 im_message_lifecycle / im_message_lifecycle_receipt /
		// im_view_once_payload 通过外键引用 im_message，直接 truncate 会被 PostgreSQL 拒绝。
		if _, err := db.Pool.Exec(context.Background(), "truncate table "+tb+" cascade"); err != nil {
			t.Fatalf("truncate %s: %v", tb, err)
		}
	}
}

func TestMigrateIdempotent(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate 1: %v", err)
	}
	var afterFirst int
	if err := db.Pool.QueryRow(ctx, "select count(*) from schema_migrations").Scan(&afterFirst); err != nil {
		t.Fatalf("count migrations after first run: %v", err)
	}
	if afterFirst == 0 {
		t.Fatalf("schema_migrations is empty after first migrate")
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate 2 (should be no-op): %v", err)
	}
	var afterSecond int
	if err := db.Pool.QueryRow(ctx, "select count(*) from schema_migrations").Scan(&afterSecond); err != nil {
		t.Fatalf("count migrations after second run: %v", err)
	}
	if afterSecond != afterFirst {
		t.Fatalf("schema_migrations changed on second migrate: before=%d after=%d", afterFirst, afterSecond)
	}
}

func TestSeqConversationMallocAndMonotonic(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	truncate(t, db, "seq_conversation", "im_message")
	s := pg.NewSeqConversation(db)
	conv := "si_pg_test_a_b"

	start, err := s.Malloc(ctx, conv, 10)
	if err != nil {
		t.Fatalf("first malloc: %v", err)
	}
	if start != 0 {
		t.Fatalf("first malloc start=%d, want 0", start)
	}
	next, err := s.Malloc(ctx, conv, 5)
	if err != nil {
		t.Fatalf("second malloc: %v", err)
	}
	if next != 10 {
		t.Fatalf("second malloc start=%d, want 10", next)
	}
	// SetMaxSeq 必须只增不减
	if err := s.SetMaxSeq(ctx, conv, 1); err != nil {
		t.Fatalf("set max seq small: %v", err)
	}
	max, err := s.GetMaxSeq(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	if max != 15 {
		t.Fatalf("GetMaxSeq=%d, want 15 (never rollback)", max)
	}
	if err := s.SetMaxSeq(ctx, conv, 20); err != nil {
		t.Fatal(err)
	}
	if max, _ = s.GetMaxSeq(ctx, conv); max != 20 {
		t.Fatalf("GetMaxSeq=%d, want 20", max)
	}
}

func TestSeqRefusesWhenBelowPersisted(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	truncate(t, db, "seq_conversation", "im_message")
	s := pg.NewSeqConversation(db)
	ms := pg.NewMessageStore(db)
	conv := "si_pg_test_safety"
	// 已持久化 seq=100 的消息，但高水位只有 50 -> 必须拒绝分配
	if _, err := ms.BatchInsert(ctx, []pg.MsgRow{{
		ServerMsgID: "srv-safety-1", ConversationID: conv, Seq: 100, SenderID: "u_a",
		SendTime: time.Now().UnixMilli(), CreateTime: time.Now().UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMaxSeq(ctx, conv, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Malloc(ctx, conv, 1); err == nil {
		t.Fatalf("malloc must fail when max_seq < persisted max seq")
	}
}

func TestIdempotencyReserve(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	truncate(t, db, "msg_idempotency")
	m := pg.NewMsgIdempotency(db)
	conv, sender, cid := "si_pg_idem", "u_a", "client-1"

	r1, created, err := m.Reserve(ctx, conv, sender, cid, "srv-1", 1000)
	if err != nil || !created {
		t.Fatalf("first reserve created=%v err=%v", created, err)
	}
	if r1.Status != model.MsgIdempotencyStatusReserved {
		t.Fatalf("status=%s", r1.Status)
	}
	r2, created, err := m.Reserve(ctx, conv, sender, cid, "srv-2", 2000)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatalf("second reserve must not create new record")
	}
	if r2.ServerMsgID != "srv-1" {
		t.Fatalf("second reserve returned serverMsgID=%s, want srv-1", r2.ServerMsgID)
	}
	if err := m.SetSeq(ctx, conv, sender, cid, 7); err != nil {
		t.Fatal(err)
	}
	r3, _ := m.Get(ctx, conv, sender, cid)
	if r3.Seq != 7 || r3.Status != model.MsgIdempotencyStatusSeqAssigned {
		t.Fatalf("after setseq seq=%d status=%s", r3.Seq, r3.Status)
	}
	if err := m.MarkPersisted(ctx, conv, sender, cid); err != nil {
		t.Fatal(err)
	}
	r4, _ := m.Get(ctx, conv, sender, cid)
	if r4.Status != model.MsgIdempotencyStatusPersisted {
		t.Fatalf("status=%s", r4.Status)
	}
	// PERSISTED 记录不能被 SetSeq 覆盖回 SEQ_ASSIGNED
	if err := m.SetSeq(ctx, conv, sender, cid, 8); err != nil {
		t.Fatal(err)
	}
	r5, _ := m.Get(ctx, conv, sender, cid)
	if r5.Status != model.MsgIdempotencyStatusPersisted {
		t.Fatalf("status=%s after setseq on persisted", r5.Status)
	}
	_ = m.Release(ctx, conv, sender, cid, "srv-1")
	r6, _ := m.Get(ctx, conv, sender, cid)
	if r6 == nil {
		t.Fatalf("release must not delete non-RESERVED record")
	}
}

func TestMessageStoreRowModel(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	truncate(t, db, "im_message")
	ms := pg.NewMessageStore(db)
	conv := "si_pg_msg"
	rows := []pg.MsgRow{
		{ServerMsgID: "srv-1", ConversationID: conv, Seq: 1, ClientMsgID: "c1", SenderID: "u_a", ContentType: 101, Content: `{"content":"hi"}`, SendTime: 1, CreateTime: 1},
		{ServerMsgID: "srv-2", ConversationID: conv, Seq: 2, ClientMsgID: "c2", SenderID: "u_a", ContentType: 101, Content: `{"content":"yo"}`, SendTime: 2, CreateTime: 2},
	}
	n, err := ms.BatchInsert(ctx, rows)
	if err != nil || n != 2 {
		t.Fatalf("insert n=%d err=%v", n, err)
	}
	// Kafka 重放：重复写入同一批消息必须被唯一约束/幂等吸收
	n, err = ms.BatchInsert(ctx, rows)
	if err != nil || n != 0 {
		t.Fatalf("replay insert n=%d err=%v, want 0", n, err)
	}
	// 同会话 seq 复用必须被唯一约束拒绝
	_, err = ms.BatchInsert(ctx, []pg.MsgRow{{ServerMsgID: "srv-dup-seq", ConversationID: conv, Seq: 2, SenderID: "u_b"}})
	if err == nil {
		t.Fatalf("duplicate (conversation_id,seq) must be rejected")
	}
	got, err := ms.GetBySeqs(ctx, conv, []int64{1, 2})
	if err != nil || len(got) != 2 {
		t.Fatalf("get by seqs len=%d err=%v", len(got), err)
	}
	if got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("unexpected seq order")
	}
	if got[1].Content != `{"content":"yo"}` {
		t.Fatalf("content mismatch: %s", got[1].Content)
	}
	page, err := ms.ListBySeqRange(ctx, conv, 0, 10, 1)
	if err != nil || len(page) != 1 || page[0].Seq != 1 {
		t.Fatalf("cursor page len=%d err=%v", len(page), err)
	}
	page2, err := ms.ListBySeqRange(ctx, conv, page[0].Seq, 10, 10)
	if err != nil || len(page2) != 1 || page2[0].Seq != 2 {
		t.Fatalf("cursor page2 len=%d err=%v", len(page2), err)
	}
	max, err := ms.MaxSeq(ctx, conv)
	if err != nil || max != 2 {
		t.Fatalf("max seq=%d err=%v", max, err)
	}
}
