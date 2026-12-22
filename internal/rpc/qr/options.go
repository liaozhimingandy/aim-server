package qr

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/cache"
	"aim/aim-server/pkg/common/storage/model"
)

const DefaultMaxGroupMembers = 500

// Options QR 邀请凭证业务选项。
type Options struct {
	// BaseURL 用于拼接完整邀请链接；为空时只返回 /invite/{token} 路径。
	BaseURL string
	// MaxGroupMembers 二维码入群的群成员上限；<=0 时使用 DefaultMaxGroupMembers。
	MaxGroupMembers int
	// TokenCache 个人邀请明文 Token 缓存；为空时使用进程内内存缓存。
	TokenCache cache.InviteTokenCache
	// Now 可注入时钟，便于测试过期逻辑。
	Now func() time.Time
}

func (o Options) nowMs() int64 {
	if o.Now != nil {
		return o.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (o Options) maxGroupMembers() int {
	if o.MaxGroupMembers <= 0 {
		return DefaultMaxGroupMembers
	}
	return o.MaxGroupMembers
}

// OptionsFromEnv 从环境变量补齐 QR 服务的可选配置。
// 显式传入的非零 Options 优先，环境变量仅作为缺省值。
// 邀请链接前缀优先读取 AIM_QR_BASE_URL，同时兼容 AIMENV_ 前缀约定。
func OptionsFromEnv(opts Options) Options {
	if opts.BaseURL == "" {
		for _, key := range []string{"AIM_QR_BASE_URL", "AIMENV_AIM_QR_BASE_URL"} {
			if v := strings.TrimSpace(os.Getenv(key)); v != "" {
				opts.BaseURL = v
				break
			}
		}
	}
	if opts.MaxGroupMembers <= 0 {
		if raw := os.Getenv("AIM_QR_MAX_GROUP_MEMBERS"); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v > 0 {
				opts.MaxGroupMembers = v
			}
		}
	}
	return opts
}

// UserProfile 好友邀请解析后返回的用户公开资料。
type UserProfile struct {
	UserID   string `json:"user_id"`
	Nickname string `json:"nickname"`
	FaceURL  string `json:"face_url"`
}

// GroupProfile 群邀请解析后返回的群公开资料（不包含群成员列表）。
type GroupProfile struct {
	GroupID          string `json:"group_id"`
	GroupName        string `json:"group_name"`
	FaceURL          string `json:"face_url"`
	Notification     string `json:"notification"`
	Introduction     string `json:"introduction"`
	OwnerUserID      string `json:"owner_user_id"`
	MemberCount      int    `json:"member_count"`
	Status           int32  `json:"status"`
	NeedVerification int32  `json:"need_verification"`
}

// FriendService 复用既有好友业务 Service 的适配接口。
type FriendService interface {
	GetUserPublicInfo(ctx context.Context, userID string) (*UserProfile, error)
	IsFriend(ctx context.Context, userID1, userID2 string) (bool, error)
	IsBlack(ctx context.Context, userID1, userID2 string) (bool, error)
	HasPendingFriendRequest(ctx context.Context, userID1, userID2 string) (bool, error)
	ApplyToAddFriend(ctx context.Context, fromUserID, toUserID, reqMsg, ex string) error
}

// JoinGroupResult 入群业务调用结果。
type JoinGroupResult struct {
	NeedApproval bool
}

// GroupService 复用既有群组业务 Service 的适配接口。
type GroupService interface {
	GetGroupPublicInfo(ctx context.Context, groupID string) (*GroupProfile, error)
	GetGroupMemberRole(ctx context.Context, groupID, userID string) (role int32, isMember bool, err error)
	IsGroupMember(ctx context.Context, groupID, userID string) (bool, error)
	IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error)
	JoinGroup(ctx context.Context, userID, groupID, reqMsg, ex string, forceApproval bool) (*JoinGroupResult, error)
}

// GroupBanChecker 群封禁查询接口，由 PostgreSQL 仓储实现。
type GroupBanChecker interface {
	IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error)
}

// CreateInviteResult 创建/刷新邀请凭证返回结果，Token 仅在此时返回。
type CreateInviteResult struct {
	Token      string            `json:"token"`
	URI        string            `json:"uri"`
	Invite     *model.InviteCode `json:"invite"`
	Reused     bool              `json:"reused,omitempty"`
	RevokedOld int               `json:"revoked_old,omitempty"`
}

// ResolveResult 解析邀请返回的公开信息。
type ResolveResult struct {
	InviteType       model.InviteType `json:"invite_type"`
	User             *UserProfile     `json:"user,omitempty"`
	Group            *GroupProfile    `json:"group,omitempty"`
	ApprovalRequired bool             `json:"approval_required"`
	ExpireAt         int64            `json:"expire_at"`
	UsageLimit       int              `json:"usage_limit"`
	RemainingUses    int              `json:"remaining_uses"`
}

// CreateGroupInviteInput 创建群邀请参数。
type CreateGroupInviteInput struct {
	GroupID          string
	ExpireAt         int64
	ExpireSeconds    int64
	UsageLimit       int
	ApprovalRequired bool
}

// ListInvitesInput 查询邀请列表参数。
type ListInvitesInput struct {
	Page       int
	PageSize   int
	InviteType *model.InviteType
	Status     *model.InviteStatus
}
