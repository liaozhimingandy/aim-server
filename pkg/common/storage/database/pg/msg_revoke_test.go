package pg

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-protocol/constant"
)

// TestMessageRevokeStore 校验「撤回独立成表 + 消息主键冲突不静默丢弃」两条结构改造的真实行为。
//
// 只在提供 AIM_TEST_DSN 时运行，且要求该库已经执行过全部迁移（见 TestMigrateEmptyDatabase）。
func TestMessageRevokeStore(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping message store integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	conv := "si_u_test_a_u_test_b_" + time.Now().Format("150405.000000000")
	// 每个用例用独立会话 + 独立主键，避免复跑互相干扰。
	if _, err := db.Pool.Exec(ctx, `delete from im_message where conversation_id=$1`, conv); err != nil {
		t.Fatalf("cleanup messages: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from im_message_revoke where conversation_id=$1`, conv); err != nil {
		t.Fatalf("cleanup revokes: %v", err)
	}

	store := NewMsg(db).(*MsgStore)

	msg := &model.MsgDataModel{
		ServerMsgID: idgen.New(),
		ClientMsgID: idgen.New(),
		SendID:      "u_test_a", RecvID: "u_test_b", SessionType: constant.SingleChatType,
		ContentType: constant.Text, Content: `{"content":"hello"}`, Seq: 1,
		SendTime: time.Now().UnixMilli(), CreateTime: time.Now().UnixMilli(),
		Status: constant.MsgStatusSendSuccess,
	}
	doc := &model.MsgDocModel{DocID: conv + ":0", Msg: make([]*model.MsgInfoModel, msgChunk)}
	doc.Msg[0] = &model.MsgInfoModel{Msg: msg}
	if err := store.Create(ctx, doc); err != nil {
		t.Fatalf("create msg: %v", err)
	}

	// 1) 相同 server_msg_id 再写一次必须显式报重复，而不是静默成功。
	dup := &model.MsgDocModel{DocID: conv + ":0", Msg: make([]*model.MsgInfoModel, msgChunk)}
	dup.Msg[0] = &model.MsgInfoModel{Msg: msg}
	if err := store.Create(ctx, dup); err == nil {
		t.Fatalf("duplicate server_msg_id must return error, got nil")
	} else if !errors.Is(err, database.ErrDuplicateKey) && !database.IsDuplicateKeyError(err) {
		t.Fatalf("duplicate server_msg_id must be ErrDuplicateKey, got %v", err)
	}

	// 2) 撤回写入独立表；重复撤回幂等（同一行被更新）。
	rv := &model.RevokeModel{UserID: "u_test_a", Nickname: "A", Role: 0, Time: time.Now().UnixMilli()}
	if _, err := store.updateOne(ctx, conv, 1, "revoke", rv); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	rv2 := &model.RevokeModel{UserID: "u_test_b", Nickname: "B", Role: 2, Time: time.Now().UnixMilli()}
	if _, err := store.updateOne(ctx, conv, 1, "revoke", rv2); err != nil {
		t.Fatalf("second revoke must be idempotent: %v", err)
	}
	var revokeRows int
	if err := db.Pool.QueryRow(ctx, `select count(*) from im_message_revoke where conversation_id=$1`, conv).Scan(&revokeRows); err != nil {
		t.Fatalf("count revokes: %v", err)
	}
	if revokeRows != 1 {
		t.Fatalf("revoke rows = %d, want 1 (idempotent upsert)", revokeRows)
	}

	// 3) 消息本身没有被写成 revoke 占位行，也没有 revoke 列。
	var placeholder int
	if err := db.Pool.QueryRow(ctx,
		`select count(*) from im_message where conversation_id=$1 and server_msg_id like 'revoke:%'`, conv).Scan(&placeholder); err != nil {
		t.Fatalf("count placeholders: %v", err)
	}
	if placeholder != 0 {
		t.Fatalf("revoke placeholder rows = %d, want 0", placeholder)
	}

	// 4) 读取时按 seq 关联撤回记录，对外仍然是 MsgRevokeNotification（协议不变）。
	infos, err := store.GetMsgBySeqIndexIn1Doc(ctx, "u_test_a", conv+":0", []int64{1})
	if err != nil {
		t.Fatalf("read msg: %v", err)
	}
	if len(infos) != 1 || infos[0].Msg == nil {
		t.Fatalf("read msg: unexpected result %+v", infos)
	}
	if infos[0].Msg.ContentType != constant.MsgRevokeNotification {
		t.Fatalf("content type = %d, want MsgRevokeNotification(%d)", infos[0].Msg.ContentType, constant.MsgRevokeNotification)
	}
	if infos[0].Revoke == nil || infos[0].Revoke.UserID != "u_test_b" {
		t.Fatalf("revoke operator not attached: %+v", infos[0].Revoke)
	}

	// 5) 会话最新消息仍然能取到（撤回不再让消息从"最新消息"里消失）。
	latest, err := store.GetNewestMsg(ctx, conv)
	if err != nil {
		t.Fatalf("newest msg: %v", err)
	}
	if latest.Msg.ContentType != constant.MsgRevokeNotification {
		t.Fatalf("latest content type = %d", latest.Msg.ContentType)
	}
}

// TestIDGeneratorPrefixFree 断言新表结构里没有遗留的 revoke 前缀行与 revoke 列依赖。
func TestNoLegacyRevokeArtifacts(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	var n int
	if err := db.Pool.QueryRow(ctx,
		`select count(*) from information_schema.columns where table_schema='public' and table_name='im_message' and column_name='revoke'`).Scan(&n); err != nil {
		t.Fatalf("check revoke column: %v", err)
	}
	if n != 0 {
		t.Fatalf("im_message.revoke still exists")
	}
}
