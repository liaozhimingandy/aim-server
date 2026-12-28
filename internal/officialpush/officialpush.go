// Package officialpush 把 AIM 既有的离线推送能力适配成官方账号广播需要的 Notifier。
//
// 边界：
//   - 只做「提醒」，不承载内容正文，也不写任何 IM 消息；
//   - 复用现有 OfflinePusher（getui / fcm / jpush / dummy），不新建推送通道；
//   - 生产配置来自 aim-push.yml；未配置时 OfflinePusher 是 dummy，调用成功但不会真的下发，
//     此时报告必须说明「推送未实际到达设备」。
package officialpush

import (
	"context"

	"aim/aim-server/internal/push/offlinepush"
	"aim/aim-server/internal/push/offlinepush/dummy"
	"aim/aim-server/internal/push/offlinepush/options"
	oa "aim/aim-server/pkg/officialaccount"
)

// Notifier 是 oa.Notifier 的生产实现。
type Notifier struct {
	pusher offlinepush.OfflinePusher
}

// New 用既有 OfflinePusher 构造 Notifier。
//
// 返回 nil 的两种情况调用方都必须把投递保持 PENDING（绝不允许谎报 DELIVERED）：
//   - pusher 为 nil：推送链路不可用；
//   - pusher 是 dummy：aim-push.yml 里 enable 未配置，调用会「成功」但没有任何设备收到。
func New(pusher offlinepush.OfflinePusher) oa.Notifier {
	if pusher == nil {
		return nil
	}
	if _, isDummy := pusher.(*dummy.Dummy); isDummy {
		return nil
	}
	return &Notifier{pusher: pusher}
}

func (n *Notifier) NotifyUsers(ctx context.Context, userIDs []string, title, content string) error {
	if len(userIDs) == 0 {
		return nil
	}
	return n.pusher.Push(ctx, userIDs, title, content, &options.Opts{})
}