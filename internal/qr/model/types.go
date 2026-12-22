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
