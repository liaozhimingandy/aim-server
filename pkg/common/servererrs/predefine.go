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

import "github.com/aim-im/aim-tools/errs"

var (
	ErrDatabase         = errs.NewCodeError(DatabaseError, "DatabaseError")
	ErrNetwork          = errs.NewCodeError(NetworkError, "NetworkError")
	ErrCallback         = errs.NewCodeError(CallbackError, "CallbackError")
	ErrCallbackContinue = errs.NewCodeError(CallbackError, "ErrCallbackContinue")

	ErrInternalServer = errs.NewCodeError(ServerInternalError, "ServerInternalError")
	ErrArgs           = errs.NewCodeError(ArgsError, "ArgsError")
	ErrNoPermission   = errs.NewCodeError(NoPermissionError, "NoPermissionError")
	ErrDuplicateKey   = errs.NewCodeError(DuplicateKeyError, "DuplicateKeyError")
	ErrRecordNotFound = errs.NewCodeError(RecordNotFoundError, "RecordNotFoundError")

	ErrUserIDNotFound   = errs.NewCodeError(UserIDNotFoundError, "UserIDNotFoundError")
	ErrAccountDisabled  = errs.NewCodeError(AccountDisabledError, "AccountDisabledError")
	ErrOfficialInvalidArgument = errs.NewCodeError(OfficialInvalidArgumentError, "OfficialInvalidArgumentError")
	ErrOfficialRateLimited     = errs.NewCodeError(OfficialRateLimitedError, "OfficialRateLimitedError")
	ErrOfficialModeration      = errs.NewCodeError(OfficialModerationPendingError, "OfficialModerationPendingError")
	ErrAccountDeleted   = errs.NewCodeError(AccountDeletedError, "AccountDeletedError")
	ErrAccountProtected = errs.NewCodeError(AccountProtectedError, "AccountProtectedError")
	ErrGroupIDNotFound  = errs.NewCodeError(GroupIDNotFoundError, "GroupIDNotFoundError")
	ErrGroupIDExisted   = errs.NewCodeError(GroupIDExisted, "GroupIDExisted")

	ErrNotInGroupYet       = errs.NewCodeError(NotInGroupYetError, "NotInGroupYetError")
	ErrDismissedAlready    = errs.NewCodeError(DismissedAlreadyError, "DismissedAlreadyError")
	ErrRegisteredAlready   = errs.NewCodeError(RegisteredAlreadyError, "RegisteredAlreadyError")
	ErrGroupTypeNotSupport = errs.NewCodeError(GroupTypeNotSupport, "")
	ErrGroupRequestHandled = errs.NewCodeError(GroupRequestHandled, "GroupRequestHandled")

	ErrData             = errs.NewCodeError(DataError, "DataError")
	ErrTokenExpired     = errs.NewCodeError(TokenExpiredError, "TokenExpiredError")
	ErrTokenInvalid     = errs.NewCodeError(TokenInvalidError, "TokenInvalidError")         //
	ErrTokenMalformed   = errs.NewCodeError(TokenMalformedError, "TokenMalformedError")     //
	ErrTokenNotValidYet = errs.NewCodeError(TokenNotValidYetError, "TokenNotValidYetError") //
	ErrTokenUnknown     = errs.NewCodeError(TokenUnknownError, "TokenUnknownError")         //
	ErrTokenKicked      = errs.NewCodeError(TokenKickedError, "TokenKickedError")
	ErrTokenNotExist    = errs.NewCodeError(TokenNotExistError, "TokenNotExistError") //

	ErrMessageHasReadDisable = errs.NewCodeError(MessageHasReadDisable, "MessageHasReadDisable")

	ErrCanNotAddYourself   = errs.NewCodeError(CanNotAddYourselfError, "CanNotAddYourselfError")
	ErrBlockedByPeer       = errs.NewCodeError(BlockedByPeer, "BlockedByPeer")
	ErrNotPeersFriend      = errs.NewCodeError(NotPeersFriend, "NotPeersFriend")
	ErrRelationshipAlready = errs.NewCodeError(RelationshipAlreadyError, "RelationshipAlreadyError")

	ErrMutedInGroup     = errs.NewCodeError(MutedInGroup, "MutedInGroup")
	ErrMutedGroup       = errs.NewCodeError(MutedGroup, "MutedGroup")
	ErrMsgAlreadyRevoke = errs.NewCodeError(MsgAlreadyRevoke, "MsgAlreadyRevoke")

	// 陌生人消息策略：非好友私聊被接收者策略拦截。
	ErrStrangerMsgRequestPending = errs.NewCodeError(StrangerMsgRequestPending, "StrangerMsgRequestPending")
	ErrStrangerMsgRejected       = errs.NewCodeError(StrangerMsgRejected, "StrangerMsgRejected")

	ErrConnOverMaxNumLimit = errs.NewCodeError(ConnOverMaxNumLimit, "ConnOverMaxNumLimit")

	ErrConnArgsErr          = errs.NewCodeError(ConnArgsErr, "args err, need token, sendID, platformID")
	ErrPushMsgErr           = errs.NewCodeError(PushMsgErr, "push msg err")
	ErrIOSBackgroundPushErr = errs.NewCodeError(IOSBackgroundPushErr, "ios background push err")

	ErrFileUploadedExpired = errs.NewCodeError(FileUploadedExpiredError, "FileUploadedExpiredError")

	// RTC 通话错误。1801-1807 独立于网关 1601-1604，避免错误语义串台。
	ErrRTCCallNotFound       = errs.NewCodeError(RTCCallNotFoundError, "RTCCallNotFound")
	ErrRTCStateConflict      = errs.NewCodeError(RTCStateConflictError, "RTCStateConflict")
	ErrRTCNoPermission       = errs.NewCodeError(RTCNoPermissionError, "RTCNoPermission")
	ErrRTCCallBusy           = errs.NewCodeError(RTCCallBusyError, "RTCCallBusy")
	ErrRTCCallTerminated     = errs.NewCodeError(RTCCallTerminatedError, "RTCCallTerminated")
	ErrRTCDisabled           = errs.NewCodeError(RTCDisabledError, "RTCDisabled")
	ErrRTCInvalidArgs        = errs.NewCodeError(RTCInvalidArgsError, "RTCInvalidArgs")
	ErrRTCDeviceUnauthorized = errs.NewCodeError(RTCDeviceUnauthorized, "RTCDeviceUnauthorized")

	// 群组通话错误
	ErrRTCGroupCallNotFound  = errs.NewCodeError(RTCGroupCallNotFoundError, "RTCGroupCallNotFound")
	ErrRTCGroupCallFull      = errs.NewCodeError(RTCGroupCallFullError, "RTCGroupCallFull")
	ErrRTCGroupCallActive    = errs.NewCodeError(RTCGroupCallActiveError, "RTCGroupCallActive")
	ErrRTCNotGroupMember     = errs.NewCodeError(RTCNotGroupMemberError, "RTCNotGroupMember")
	ErrRTCGroupCallForbidden = errs.NewCodeError(RTCGroupCallForbiddenError, "RTCGroupCallForbidden")
)

