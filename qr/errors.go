package qr

import "aim/aim-server/pkg/common/servererrs"

// QR 模块错误实例。错误码集中定义在 servererrs/code.go（1901-1910），
// 其余业务语义（已是好友、黑名单、不能添加自己等）直接复用 servererrs 既有错误。
// 子包直接使用 servererrs 中的同名变量，这里导出别名方便外部调用方与测试引用。
var (
	ErrInviteNotFound        = servererrs.ErrInviteNotFound
	ErrInviteExpired         = servererrs.ErrInviteExpired
	ErrInviteRevoked         = servererrs.ErrInviteRevoked
	ErrInviteExhausted       = servererrs.ErrInviteExhausted
	ErrInviteNoPermission    = servererrs.ErrInviteNoPermission
	ErrInviteTargetNotFound  = servererrs.ErrInviteTargetNotFound
	ErrFriendRequestExists   = servererrs.ErrFriendRequestExists
	ErrGroupMemberExists     = servererrs.ErrGroupMemberExists
	ErrGroupFull             = servererrs.ErrGroupFull
	ErrGroupMemberBanned     = servererrs.ErrGroupMemberBanned
	ErrInvalidToken          = servererrs.ErrInvalidInviteToken
	ErrInvalidInviteType     = servererrs.ErrInvalidInviteType
	ErrInviteInvalidArgument = servererrs.ErrInvalidInviteArgument
)
