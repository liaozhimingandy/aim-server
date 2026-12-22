package model

// InviteType 邀请凭证类型。
type InviteType int16

const (
	InviteTypeFriend InviteType = 1
	InviteTypeGroup  InviteType = 2
)

func (t InviteType) Valid() bool {
	return t == InviteTypeFriend || t == InviteTypeGroup
}

// InviteStatus 邀请凭证状态。
type InviteStatus int16

const (
	InviteStatusActive    InviteStatus = 1
	InviteStatusRevoked   InviteStatus = 2
	InviteStatusExpired   InviteStatus = 3
	InviteStatusExhausted InviteStatus = 4
)

func (s InviteStatus) Valid() bool {
	return s >= InviteStatusActive && s <= InviteStatusExhausted
}

// InviteUsageStatus 使用记录状态：预占、成功、已退还。
type InviteUsageStatus int16

const (
	InviteUsagePending   InviteUsageStatus = 1
	InviteUsageSucceeded InviteUsageStatus = 2
	InviteUsageRefunded  InviteUsageStatus = 3
)

// InviteAction 使用记录对应的业务动作。
const (
	InviteActionFriendApply = "friend_apply"
	InviteActionGroupJoin   = "group_join"
	InviteActionGroupApply  = "group_apply"
)

// InviteCode 对应 im_invite_code，数据库只保存 Token 的 SHA256 摘要。
type InviteCode struct {
	ID               int64        `json:"id"`
	CodeHash         string       `json:"-"`
	InviteType       InviteType   `json:"invite_type"`
	CreatorUserID    string       `json:"creator_user_id"`
	TargetID         string       `json:"target_id"`
	ExpireAt         int64        `json:"expire_at"`
	UsageLimit       int          `json:"usage_limit"`
	UsageCount       int          `json:"usage_count"`
	ApprovalRequired bool         `json:"approval_required"`
	Status           InviteStatus `json:"status"`
	CreatedAt        int64        `json:"created_at"`
	UpdatedAt        int64        `json:"updated_at"`
}

// IsExpired 判断邀请是否已过期。ExpireAt 为 0 表示永久有效。
func (c *InviteCode) IsExpired(nowMs int64) bool {
	return c.ExpireAt > 0 && nowMs >= c.ExpireAt
}

// IsExhausted 判断邀请次数是否已经耗尽。UsageLimit 为 0 表示不限次数。
func (c *InviteCode) IsExhausted() bool {
	return c.UsageLimit > 0 && c.UsageCount >= c.UsageLimit
}

// Available 返回邀请当前是否可用。
func (c *InviteCode) Available(nowMs int64) bool {
	return c.Status == InviteStatusActive && !c.IsExpired(nowMs) && !c.IsExhausted()
}

// InviteUsage 对应 im_invite_usage，记录预占、成功与退还。
type InviteUsage struct {
	ID         int64             `json:"id"`
	InviteID   int64             `json:"invite_id"`
	CodeHash   string            `json:"-"`
	UserID     string            `json:"user_id"`
	Action     string            `json:"action"`
	BusinessID string            `json:"business_id"`
	Status     InviteUsageStatus `json:"status"`
	CreatedAt  int64             `json:"created_at"`
	UpdatedAt  int64             `json:"updated_at"`
}
