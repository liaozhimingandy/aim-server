package officialpush

import (
	"context"
	"testing"

	"aim/aim-server/internal/push/offlinepush"
	"aim/aim-server/internal/push/offlinepush/dummy"
	"aim/aim-server/internal/push/offlinepush/options"
)

// dummyOfflinePusher 用于验证「未配置推送时不得谎报送达」。
func TestNewRejectsDummyPusher(t *testing.T) {
	if n := New(nil); n != nil {
		t.Fatal("nil pusher must yield nil notifier")
	}
	if n := New(dummy.NewClient()); n != nil {
		t.Fatal("dummy pusher must yield nil notifier (deliveries stay PENDING)")
	}
}

type recordingPusher struct {
	calls int
	users []string
}

func (r *recordingPusher) Push(_ context.Context, userIDs []string, title, content string, _ *options.Opts) error {
	r.calls++
	r.users = append(r.users, userIDs...)
	return nil
}

var _ offlinepush.OfflinePusher = (*recordingPusher)(nil)

// TestNotifyUsersFanout 验证一次广播只调一次推送、目标用户原样透传。
func TestNotifyUsersFanout(t *testing.T) {
	rec := &recordingPusher{}
	n := New(rec)
	if n == nil {
		t.Fatal("recording pusher must yield a notifier")
	}
	if err := n.NotifyUsers(context.Background(), []string{"u1", "u2"}, "标题", "摘要"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if rec.calls != 1 || len(rec.users) != 2 {
		t.Fatalf("calls=%d users=%v", rec.calls, rec.users)
	}
	// 空目标不应触发推送。
	if err := n.NotifyUsers(context.Background(), nil, "t", "c"); err != nil {
		t.Fatalf("notify empty: %v", err)
	}
	if rec.calls != 1 {
		t.Fatalf("empty target must not push, calls=%d", rec.calls)
	}
}
