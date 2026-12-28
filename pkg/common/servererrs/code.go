// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package servererrs

// UnknownCode represents the error code when code is not parsed or parsed code equals 0.
const UnknownCode = 1000

// Error codes for various error scenarios.
const (
	FormattingError      = 10001 // Error in formatting
	HasRegistered        = 10002 // user has already registered
	NotRegistered        = 10003 // user is not registered
	PasswordErr          = 10004 // Password error
	GetIMTokenErr        = 10005 // Error in getting IM token
	RepeatSendCode       = 10006 // Repeat sending code
	MailSendCodeErr      = 10007 // Error in sending code via email
	SmsSendCodeErr       = 10008 // Error in sending code via SMS
	CodeInvalidOrExpired = 10009 // Code is invalid or expired
	RegisterFailed       = 10010 // Registration failed
	ResetPasswordFailed  = 10011 // Resetting password failed
	RegisterLimit        = 10012 // Registration limit exceeded
	LoginLimit           = 10013 // Login limit exceeded
	InvitationError      = 10014 // Error in invitation
)

// General error codes.
const (
	NoError       = 0     // No error
	DatabaseError = 90002 // Database error (redis/mysql, etc.)
	NetworkError  = 90004 // Network error
	DataError     = 90007 // Data error

	CallbackError = 80000

	// General error codes.
	ServerInternalError = 500  // Server internal error
	ArgsError           = 1001 // Input parameter error
	NoPermissionError   = 1002 // Insufficient permission
	DuplicateKeyError   = 1003
	RecordNotFoundError = 1004 // Record does not exist

	// Account error codes.
	UserIDNotFoundError    = 1101 // UserID does not exist or is not registered
	RegisteredAlreadyError = 1102 // user is already registered
	AccountDisabledError   = 1103 // 用户账号已被管理员禁用
	AccountDeletedError    = 1104 // 用户账号已删除
	AccountProtectedError  = 1105 // 目标账号受保护，禁止禁用/恢复

	// Group error codes.
	GroupIDNotFoundError  = 1201 // GroupID does not exist
	GroupIDExisted        = 1202 // GroupID already exists
	NotInGroupYetError    = 1203 // Not in the group yet
	DismissedAlreadyError = 1204 // Group has already been dismissed
	GroupTypeNotSupport   = 1205
	GroupRequestHandled   = 1206

	// Relationship error codes.
	CanNotAddYourselfError   = 1301 // Cannot add yourself as a friend
	BlockedByPeer            = 1302 // Blocked by the peer
	NotPeersFriend           = 1303 // Not the peer's friend
	RelationshipAlreadyError = 1304 // Already in a friend relationship

	// Message error codes.
	MessageHasReadDisable = 1401
	MutedInGroup          = 1402 // Member muted in the group
	MutedGroup            = 1403 // Group is muted
	MsgAlreadyRevoke      = 1404 // Message already revoked
	// 陌生人消息策略相关：非好友私聊被接收者策略拦截。
	StrangerMsgRequestPending = 1405 // 陌生人消息请求待处理，连续发送额度已用尽
	StrangerMsgRejected       = 1406 // 接收者已拒绝或屏蔽陌生人的消息请求

	// Token error codes.
	TokenExpiredError     = 1501
	TokenInvalidError     = 1502
	TokenMalformedError   = 1503
	TokenNotValidYetError = 1504
	TokenUnknownError     = 1505
	TokenKickedError      = 1506
	TokenNotExistError    = 1507

	// Long connection gateway error codes.
	ConnOverMaxNumLimit  = 1601
	ConnArgsErr          = 1602
	PushMsgErr           = 1603
	IOSBackgroundPushErr = 1604

	// S3 error codes.
	FileUploadedExpiredError = 1701 // Upload expired

	// RTC call error codes. 不能复用 1601-1604：那是长连接网关的错误码，
	// 复用会导致 errs 无法区分 "网关参数错误" 和 "通话状态冲突"。
	RTCCallNotFoundError   = 1801 // 通话不存在
	RTCStateConflictError  = 1802 // 通话状态冲突
	RTCNoPermissionError   = 1803 // 不是该通话参与者
	RTCCallBusyError       = 1804 // 任一方已有进行中的通话
	RTCCallTerminatedError = 1805 // 通话已结束
	RTCDisabledError       = 1806 // RTC 未启用或 LiveKit 未配置
	RTCInvalidArgsError    = 1807 // 通话参数非法（自己打自己、callType 非法等）
	RTCDeviceUnauthorized  = 1808 // 设备未获授权：不是本通话为该用户绑定的设备

	// 群组通话错误码（1809-1813），延续 RTC 段，避免与 1601-1604 / 1201-1206 冲突。
	RTCGroupCallNotFoundError  = 1809 // 群通话不存在
	RTCGroupCallFullError      = 1810 // 群通话人数已满
	RTCGroupCallActiveError    = 1811 // 该群已有进行中的群通话
	RTCNotGroupMemberError     = 1812 // 非群成员 / 群不存在 / 群已解散
	RTCGroupCallForbiddenError = 1813 // 群权限不足（禁言成员、非管理员执行管理动作等）

	// QR 邀请凭证错误码（1901-1910），独立于已有关系/群/通话错误段。
	InviteNotFoundError            = 1901 // 邀请码不存在
	InviteExpiredError             = 1902 // 邀请码已过期
	InviteRevokedError             = 1903 // 邀请码已撤销
	InviteExhaustedError           = 1904 // 邀请码次数已耗尽
	InviteNoPermissionError        = 1905 // 无权限创建/撤销该邀请
	InviteTargetNotFoundError      = 1906 // 邀请目标不存在
	InviteFriendRequestExistsError = 1907 // 已存在待处理的好友申请
	InviteGroupMemberExistsError   = 1908 // 已经是群成员
	InviteGroupFullError           = 1909 // 群成员已满
	InviteGroupMemberBannedError   = 1910 // 用户被群封禁

	// 官方账号错误码（1951-1960）。1951 与 SDK Core 的 CodeOfficialInvalidArgument 对齐。
	OfficialInvalidArgumentError   = 1951 // 官方账号参数非法
	OfficialRateLimitedError       = 1952 // 官方账号操作触发频率限制
	OfficialModerationPendingError = 1953 // 内容已提交人工审核，尚未对外可见
)

