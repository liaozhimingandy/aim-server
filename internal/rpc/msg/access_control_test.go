package msg

import (
	"context"
	"strings"
	"testing"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/mcontext"
)

func newAuthTestServer() *msgServer {
	return &msgServer{config: &Config{Share: config.Share{IMAdminUserID: []string{"admin"}}}}
}

func requireNoPermission(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected permission error, got nil", name)
	}
	if !strings.Contains(err.Error(), "ownerUserID") && !servererrs.ErrNoPermission.Is(err) {
		t.Fatalf("%s: expected ErrNoPermission, got %v", name, err)
	}
}

// TestMessageReadRPCsRejectSpoofedUserID 覆盖 WebSocket/REST 伪造载荷 userID 读取或修改他人消息状态的横向越权。
func TestMessageReadRPCsRejectSpoofedUserID(t *testing.T) {
	m := newAuthTestServer()
	ctx := mcontext.WithOpUserIDContext(context.Background(), "alice")

	if _, err := m.PullMessageBySeqs(ctx, &sdkws.PullMessageBySeqsReq{UserID: "bob"}); err == nil {
		t.Fatal("PullMessageBySeqs allowed spoofed userID")
	} else {
		requireNoPermission(t, "PullMessageBySeqs", err)
	}
	if _, err := m.GetSeqMessage(ctx, &msg.GetSeqMessageReq{UserID: "bob"}); err == nil {
		t.Fatal("GetSeqMessage allowed spoofed userID")
	} else {
		requireNoPermission(t, "GetSeqMessage", err)
	}
	if _, err := m.GetConversationsHasReadAndMaxSeq(ctx, &msg.GetConversationsHasReadAndMaxSeqReq{UserID: "bob"}); err == nil {
		t.Fatal("GetConversationsHasReadAndMaxSeq allowed spoofed userID")
	} else {
		requireNoPermission(t, "GetConversationsHasReadAndMaxSeq", err)
	}
	if _, err := m.SetConversationHasReadSeq(ctx, &msg.SetConversationHasReadSeqReq{UserID: "bob", ConversationID: "si_a$b", HasReadSeq: 1}); err == nil {
		t.Fatal("SetConversationHasReadSeq allowed spoofed userID")
	} else {
		requireNoPermission(t, "SetConversationHasReadSeq", err)
	}
	if _, err := m.MarkMsgsAsRead(ctx, &msg.MarkMsgsAsReadReq{UserID: "bob", ConversationID: "si_a$b", Seqs: []int64{1}}); err == nil {
		t.Fatal("MarkMsgsAsRead allowed spoofed userID")
	} else {
		requireNoPermission(t, "MarkMsgsAsRead", err)
	}
	if _, err := m.MarkConversationAsRead(ctx, &msg.MarkConversationAsReadReq{UserID: "bob", ConversationID: "si_a$b", HasReadSeq: 1}); err == nil {
		t.Fatal("MarkConversationAsRead allowed spoofed userID")
	} else {
		requireNoPermission(t, "MarkConversationAsRead", err)
	}
	if _, err := m.GetLastMessage(ctx, &msg.GetLastMessageReq{UserID: "bob", ConversationIDs: []string{"si_a$b"}}); err == nil {
		t.Fatal("GetLastMessage allowed spoofed userID")
	} else {
		requireNoPermission(t, "GetLastMessage", err)
	}
}

func TestMessageReadRPCsRejectMissingIdentity(t *testing.T) {
	m := newAuthTestServer()
	ctx := context.Background()
	if _, err := m.GetSeqMessage(ctx, &msg.GetSeqMessageReq{UserID: "bob"}); err == nil {
		t.Fatal("GetSeqMessage allowed unauthenticated request")
	} else {
		requireNoPermission(t, "GetSeqMessage/unauthenticated", err)
	}
}

func TestValidateReadSeqBound(t *testing.T) {
	if err := validateReadSeqBound(0, 0); err != nil {
		t.Fatalf("zero bound should pass: %v", err)
	}
	if err := validateReadSeqBound(5, 5); err != nil {
		t.Fatalf("exact max bound should pass: %v", err)
	}
	if err := validateReadSeqBound(-1, 5); err == nil {
		t.Fatal("negative hasReadSeq should be rejected")
	}
	if err := validateReadSeqBound(1<<40, 5); err == nil {
		t.Fatal("hasReadSeq above maxSeq should be rejected (unbounded loop guard)")
	}
}

func TestResolveMaxReadSeq(t *testing.T) {
	got, err := resolveMaxReadSeq([]int64{5, 3, 9, 7})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 9 {
		t.Fatalf("max read seq = %d, want 9 (must not trust last element)", got)
	}
	if _, err := resolveMaxReadSeq([]int64{1, -1, 2}); err == nil {
		t.Fatal("negative seq should be rejected")
	}
}