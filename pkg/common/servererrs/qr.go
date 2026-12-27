package servererrs

import "github.com/aim-im/aim-tools/errs"

// QR 邀请凭证模块错误。错误码见 code.go 的 1901-1910。
var (
	ErrInviteNotFound        = errs.NewCodeError(InviteNotFoundError, "InviteNotFound")
	ErrInviteExpired         = errs.NewCodeError(InviteExpiredError, "InviteExpired")
	ErrInviteRevoked         = errs.NewCodeError(InviteRevokedError, "InviteRevoked")
	ErrInviteExhausted       = errs.NewCodeError(InviteExhaustedError, "InviteExhausted")
	ErrInviteNoPermission    = errs.NewCodeError(InviteNoPermissionError, "InviteNoPermission")
	ErrInviteTargetNotFound  = errs.NewCodeError(InviteTargetNotFoundError, "InviteTargetNotFound")
	ErrFriendRequestExists   = errs.NewCodeError(InviteFriendRequestExistsError, "FriendRequestExists")
	ErrGroupMemberExists     = errs.NewCodeError(InviteGroupMemberExistsError, "GroupMemberExists")
	ErrGroupFull             = errs.NewCodeError(InviteGroupFullError, "GroupFull")
	ErrGroupMemberBanned     = errs.NewCodeError(InviteGroupMemberBannedError, "GroupMemberBanned")
	ErrInvalidInviteToken    = errs.NewCodeError(ArgsError, "InvalidInviteToken")
	ErrInvalidInviteType     = errs.NewCodeError(ArgsError, "InvalidInviteType")
	ErrInvalidInviteArgument = errs.NewCodeError(ArgsError, "InvalidInviteArgument")
)
