package database

import (
	"context"

	"aim/aim-server/pkg/common/storage/model"
)

// Privacy 定义陌生人消息策略与陌生人消息请求的存取。
// PostgreSQL 是权威数据源；Redis 不缓存这两类状态，保证设置修改后立即生效。
type Privacy interface {
	// GetPolicy 返回用户的陌生人消息策略；没有记录时返回 defaultPolicy。
	GetPolicy(ctx context.Context, userID string, defaultPolicy int32) (int32, error)
	// SetPolicy 写入或更新策略。
	SetPolicy(ctx context.Context, userID string, policy int32) error
	// GetRequest 返回 fromUserID → toUserID 的请求记录；不存在时返回 (nil, nil)。
	GetRequest(ctx context.Context, fromUserID, toUserID string) (*model.StrangerMsgRequest, error)
	// ListRequests 按状态过滤接收者的请求列表；statuses 为空表示不过滤。
	ListRequests(ctx context.Context, userID string, statuses []int32) ([]*model.StrangerMsgRequest, error)
	// SetRequestStatus 更新请求状态（接受/拒绝/屏蔽），记录不存在时创建。
	SetRequestStatus(ctx context.Context, fromUserID, toUserID string, status int32) error
	// TryConsumeRequest 在“允许陌生人消息请求”策略下原子占用一条发送额度：
	// 没有记录时创建 pending 记录并计数 1；已是 pending 且未超限时计数 +1；
	// 超过 maxCount 或状态不是 pending 时返回 allowed=false 与当前状态。
	TryConsumeRequest(ctx context.Context, fromUserID, toUserID string, maxCount int32) (allowed bool, req *model.StrangerMsgRequest, err error)
}
