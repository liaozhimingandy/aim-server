package pg

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
)

// 阅后即焚的真实 PostgreSQL 集成测试。
//
//	AIM_PG_DSN="postgres://aim:aim123@aim-postgres:5432/aim_ephemeral_test?sslmode=disable" \
//	  go test ./pkg/common/storage/database/pg -run TestEphemeral -v
//
// 时间推进一律通过注入时钟（NewEphemeralWithClock）与直接写 expire_at 完成，
// 不修改系统时间、也不真实等待几十秒。
func ephemeralTestStore(t *testing.T) (store database.Ephemeral, closeFn func()) {
	dsn := os.Getenv("AIM_PG_DSN")
	if dsn == "" {
		t.Skip("AIM_PG_DSN not set, skip ephemeral integration test")
	}
	ctx := context.Background()
	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return NewEphemeral(db), db.Close
}

func mustExec(t *testing.T, dsn string, sql string, args ...any) {
	// 仅为测试准备 im_message 行，直接走 pgx。
	ctx := context.Background()
	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if _, err := db.conn(ctx).Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec %s: %v", sql, err)
	}
}

func insertTestMessage(t *testing.T, messageID, conversationID, content, ex string) {
	mustExec(t, os.Getenv("AIM_PG_DSN"),
		`insert into im_message (server_msg_id, conversation_id, seq, client_msg_id, sender_id, recv_id, group_id,
		      session_type, msg_from, content_type, content, ex, send_time, create_time, update_time)
		 values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13,$13)
		 on conflict (server_msg_id) do nothing`,
		messageID, conversationID, time.Now().UnixNano()%1000000, "c-"+messageID, "u1", "u2", "",
		1, 100, 101, content, ex, time.Now().UnixMilli())
}

func readMessageContent(t *testing.T, messageID string) (content, ex string) {
	ctx := context.Background()
	db, err := openDSN(ctx, os.Getenv("AIM_PG_DSN"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.conn(ctx).QueryRow(ctx,
		`select content, ex from im_message where server_msg_id=$1`, messageID).Scan(&content, &ex); err != nil {
		t.Fatalf("select message: %v", err)
	}
	return content, ex
}

func TestEphemeralPolicyAndVersions(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_test_%d", time.Now().UnixNano())

	p, err := store.GetPolicy(ctx, conv)
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if p.Mode != model.LifecycleModeNone || p.PolicyVersion != 0 {
		t.Fatalf("default policy should be none/0, got %s/%d", p.Mode, p.PolicyVersion)
	}

	p1, err := store.SetPolicy(ctx, conv, model.LifecycleModeAfterRead, 5, "u1")
	if err != nil {
		t.Fatalf("set policy: %v", err)
	}
	if p1.PolicyVersion != 1 || p1.Mode != model.LifecycleModeAfterRead || p1.DurationSeconds != 5 {
		t.Fatalf("unexpected policy v1: %+v", p1)
	}
	p2, err := store.SetPolicy(ctx, conv, model.LifecycleModeAfterSend, 86400, "u2")
	if err != nil {
		t.Fatalf("set policy 2: %v", err)
	}
	if p2.PolicyVersion != 2 {
		t.Fatalf("policy version must increase, got %d", p2.PolicyVersion)
	}
	got, err := store.GetPolicy(ctx, conv)
	if err != nil {
		t.Fatalf("get policy 2: %v", err)
	}
	if got.Mode != model.LifecycleModeAfterSend || got.DurationSeconds != 86400 || got.PolicyVersion != 2 {
		t.Fatalf("policy not persisted: %+v", got)
	}
}

func TestEphemeralAfterSendExpireAndPurge(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_send_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_send_%d", time.Now().UnixNano())

	snap := &model.LifecycleSnapshot{Mode: model.LifecycleModeAfterSend, DurationSeconds: 86400,
		PolicyVersion: 1, Status: model.LifecycleStatusActive}
	ex, err := model.AttachLifecycleToEx("", snap)
	if err != nil {
		t.Fatalf("attach ex: %v", err)
	}
	insertTestMessage(t, messageID, conv, "secret text", ex)

	past := time.Now().Add(-time.Second)
	if err := store.CreateLifecycle(ctx, &model.LifecycleRecord{
		MessageID: messageID, ConversationID: conv, Seq: 1, Mode: model.LifecycleModeAfterSend,
		DurationSeconds: 86400, PolicyVersion: 1, Status: model.LifecycleStatusActive, ExpireAt: &past,
	}); err != nil {
		t.Fatalf("create lifecycle: %v", err)
	}

	due, err := store.ClaimDueLifecycles(ctx, 50, time.Now())
	if err != nil {
		t.Fatalf("claim due: %v", err)
	}
	found := false
	for _, rec := range due {
		if rec.MessageID == messageID {
			found = true
			if rec.Status != model.LifecycleStatusExpired {
				t.Fatalf("claimed record should be expired, got %s", rec.Status)
			}
		}
	}
	if !found {
		t.Fatalf("due lifecycle not claimed")
	}
	// 幂等：第二次领取不会再拿到这条已经 expired 的记录。
	again, err := store.ClaimDueLifecycles(ctx, 50, time.Now())
	if err != nil {
		t.Fatalf("claim due again: %v", err)
	}
	for _, rec := range again {
		if rec.MessageID == messageID {
			t.Fatalf("expired record must not be claimed twice")
		}
	}

	if err := store.PurgeMessageContent(ctx, messageID, time.Now()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if err := store.MarkPurged(ctx, messageID, time.Now()); err != nil {
		t.Fatalf("mark purged: %v", err)
	}
	content, newEx := readMessageContent(t, messageID)
	if content == "secret text" {
		t.Fatalf("content must be cleared after purge")
	}
	if newEx == "" {
		t.Fatalf("lifecycle snapshot must survive purge (ex=%q)", newEx)
	}
	rec, err := store.GetLifecycle(ctx, messageID)
	if err != nil || rec == nil {
		t.Fatalf("get lifecycle: %v %v", rec, err)
	}
	if rec.Status != model.LifecycleStatusPurged || !rec.ContentPurged {
		t.Fatalf("lifecycle should be purged, got %+v", rec)
	}
}

func TestEphemeralAfterReadFirstReadWins(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_read_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_read_%d", time.Now().UnixNano())

	if err := store.CreateLifecycle(ctx, &model.LifecycleRecord{
		MessageID: messageID, ConversationID: conv, Seq: 1, Mode: model.LifecycleModeAfterRead,
		DurationSeconds: 5, PolicyVersion: 1, Status: model.LifecycleStatusActive,
	}); err != nil {
		t.Fatalf("create lifecycle: %v", err)
	}
	now := time.Now()
	expire := now.Add(5 * time.Second)
	first, isFirst, err := store.MarkReadSingle(ctx, messageID, now, expire)
	if err != nil || !isFirst {
		t.Fatalf("first read must win: %v %v", isFirst, err)
	}
	if first.ExpireAt == nil {
		t.Fatalf("expire_at must be set on first read")
	}
	second, isFirst2, err := store.MarkReadSingle(ctx, messageID, now.Add(time.Minute), now.Add(time.Minute+5*time.Second))
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if isFirst2 {
		t.Fatalf("second read must not be first")
	}
	if second.ExpireAt == nil || !second.ExpireAt.Equal(*first.ExpireAt) {
		t.Fatalf("expire_at must not change after first read: %v vs %v", second.ExpireAt, first.ExpireAt)
	}
}

func TestEphemeralGroupReceiptsPurgeOnlyWhenAllExpired(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("sg_ephemeral_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_group_%d", time.Now().UnixNano())

	if err := store.CreateLifecycle(ctx, &model.LifecycleRecord{
		MessageID: messageID, ConversationID: conv, Seq: 1, Mode: model.LifecycleModeAfterRead,
		DurationSeconds: 5, PolicyVersion: 1, Status: model.LifecycleStatusActive,
	}); err != nil {
		t.Fatalf("create lifecycle: %v", err)
	}
	now := time.Now()
	if _, err := store.MarkReadReceipt(ctx, messageID, conv, "u1", now, now.Add(5*time.Second)); err != nil {
		t.Fatalf("receipt u1: %v", err)
	}
	if first, err := store.MarkReadReceipt(ctx, messageID, conv, "u1", now, now.Add(5*time.Second)); err != nil || first {
		t.Fatalf("duplicate receipt must be idempotent: %v %v", first, err)
	}
	if _, err := store.MarkReadReceipt(ctx, messageID, conv, "u2", now, now.Add(time.Hour)); err != nil {
		t.Fatalf("receipt u2: %v", err)
	}

	// 只有 u1 到期，u2 还在计时 → 不能整体清除。
	due, err := store.ClaimDueGroupReceipts(ctx, 50, now.Add(10*time.Second))
	if err != nil {
		t.Fatalf("claim group receipts: %v", err)
	}
	for _, rec := range due {
		if rec.MessageID == messageID {
			t.Fatalf("message must not expire while a member is still counting down")
		}
	}
	// 全员到期后才整体过期。
	due2, err := store.ClaimDueGroupReceipts(ctx, 50, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("claim group receipts 2: %v", err)
	}
	found := false
	for _, rec := range due2 {
		if rec.MessageID == messageID {
			found = true
		}
	}
	if !found {
		t.Fatalf("message should expire after all receipts expired")
	}
}

func TestEphemeralViewOnceConcurrentOpen(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_view_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_view_%d", time.Now().UnixNano())

	if err := store.StashViewOncePayload(ctx, messageID, `{"url":"https://file.example/a.jpg"}`); err != nil {
		t.Fatalf("stash: %v", err)
	}
	now := time.Now()
	if _, first, err := store.OpenViewOnce(ctx, messageID, conv, "u2", now, time.Minute); err != nil || !first {
		t.Fatalf("first open must succeed: %v %v", first, err)
	}
	if _, first2, err := store.OpenViewOnce(ctx, messageID, conv, "u2", now, time.Minute); err != nil || first2 {
		t.Fatalf("second open must be rejected: %v %v", first2, err)
	}
	// 另一个接收者仍有自己的那一次额度吗？——一次性查看是「每个接收者一次」，
	// 这里验证同一用户被限制、不同用户互不影响。
	if _, firstOther, err := store.OpenViewOnce(ctx, messageID, conv, "u3", now, time.Minute); err != nil || !firstOther {
		t.Fatalf("other member should have own single view: %v %v", firstOther, err)
	}
	payload, err := store.LoadViewOncePayload(ctx, messageID)
	if err != nil || payload == "" {
		t.Fatalf("payload should be readable before purge: %v %v", payload, err)
	}
	// 过期清除正文时必须把保险箱一起删掉。
	if err := store.PurgeMessageContent(ctx, messageID, now); err != nil {
		t.Fatalf("purge: %v", err)
	}
	payloadAfter, err := store.LoadViewOncePayload(ctx, messageID)
	if err != nil {
		t.Fatalf("load payload after purge: %v", err)
	}
	if payloadAfter != "" {
		t.Fatalf("view-once payload must be deleted on purge, got %q", payloadAfter)
	}
}

func TestEphemeralMessageSenderLookup(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_sender_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_sender_%d", time.Now().UnixNano())
	insertTestMessage(t, messageID, conv, "hi", "")

	senderID, conversationID, err := store.GetMessageSender(ctx, messageID)
	if err != nil {
		t.Fatalf("get sender: %v", err)
	}
	if senderID != "u1" || conversationID != conv {
		t.Fatalf("sender/conversation mismatch: %s / %s (want u1 / %s)", senderID, conversationID, conv)
	}
	// 不存在的消息必须返回空串而不是报错：接口层据此返回「不属于该会话」而不是 500。
	senderID, conversationID, err = store.GetMessageSender(ctx, "msg_not_exists")
	if err != nil {
		t.Fatalf("get sender missing: %v", err)
	}
	if senderID != "" || conversationID != "" {
		t.Fatalf("missing message should return empty, got %s / %s", senderID, conversationID)
	}
}

func TestEphemeralReconcileFromMessageEx(t *testing.T) {
	store, closeFn := ephemeralTestStore(t)
	defer closeFn()
	ctx := context.Background()
	conv := fmt.Sprintf("si_ephemeral_reconcile_%d", time.Now().UnixNano())
	messageID := fmt.Sprintf("msg_reconcile_%d", time.Now().UnixNano())

	snap := &model.LifecycleSnapshot{Mode: model.LifecycleModeAfterRead, DurationSeconds: 30,
		PolicyVersion: 3, Status: model.LifecycleStatusActive}
	ex, err := model.AttachLifecycleToEx("", snap)
	if err != nil {
		t.Fatalf("attach ex: %v", err)
	}
	insertTestMessage(t, messageID, conv, "hello", ex)

	if _, err := store.ReconcileLifecycles(ctx, time.Now().Add(-time.Hour), 500); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	rec, err := store.GetLifecycle(ctx, messageID)
	if err != nil || rec == nil {
		t.Fatalf("reconciled lifecycle missing: %v %v", rec, err)
	}
	if rec.Mode != model.LifecycleModeAfterRead || rec.DurationSeconds != 30 || rec.PolicyVersion != 3 {
		t.Fatalf("reconciled lifecycle mismatch: %+v", rec)
	}
}
