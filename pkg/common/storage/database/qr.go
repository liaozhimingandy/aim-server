package database

import (
	"context"

	"aim/aim-server/pkg/common/storage/model"
)

// InviteListFilter 邀请凭证列表筛选条件。
type InviteListFilter struct {
	CreatorUserID string
	InviteType    *model.InviteType
	Status        *model.InviteStatus
	Offset        int
	Limit         int
}

// InviteReserveResult 一次次数预占的结果。
type InviteReserveResult struct {
	Invite  *model.InviteCode
	UsageID int64
}

// Invite 定义邀请凭证与群封禁检查的持久化接口。
type Invite interface {
	// GetOrCreateFriendInvite 在事务内复用有效的个人邀请；无有效邀请时创建新邀请。
	GetOrCreateFriendInvite(ctx context.Context, invite *model.InviteCode, nowMs int64) (*model.InviteCode, bool, error)
	// Create 创建新邀请凭证。
	Create(ctx context.Context, invite *model.InviteCode) (*model.InviteCode, error)
	// ReplaceActiveInvites 在同一事务内撤销指定范围内全部有效邀请并插入新邀请。
	ReplaceActiveInvites(ctx context.Context, creatorUserID string, inviteType model.InviteType, targetID string, invite *model.InviteCode, nowMs int64) (int, error)
	// FindByCodeHash 按 Token 摘要查询邀请。
	FindByCodeHash(ctx context.Context, codeHash string) (*model.InviteCode, error)
	// MarkExpired 将仍为有效状态的已过期邀请标记为过期。
	MarkExpired(ctx context.Context, id int64, nowMs int64) error
	// Revoke 撤销邀请（仅创建者可撤销），已撤销时幂等返回。
	Revoke(ctx context.Context, id int64, creatorUserID string, nowMs int64) (*model.InviteCode, error)
	// ReserveUsage 在单事务内完成校验、次数预占与使用记录写入；并发下不会超过 usage_limit。
	ReserveUsage(ctx context.Context, codeHash, userID, action string, nowMs int64) (*InviteReserveResult, error)
	// CompleteUsage 将预占标记为业务成功并记录业务 ID。
	CompleteUsage(ctx context.Context, usageID int64, businessID string, nowMs int64) error
	// RefundUsage 业务确定性失败时退还预占次数（幂等；已撤销/过期状态不会被退款改回有效）。
	RefundUsage(ctx context.Context, usageID int64, nowMs int64) error
	// List 分页查询创建者的邀请凭证。
	List(ctx context.Context, filter InviteListFilter) (int64, []*model.InviteCode, error)
	// IsGroupBanned 查询用户是否在群封禁名单中。
	IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error)
}
