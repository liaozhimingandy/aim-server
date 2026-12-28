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

package msg

import (
	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/common/servererrs"
	"context"
	"strings"
	"github.com/aim-im/aim-tools/utils/datautil"
	"github.com/aim-im/aim-tools/utils/timeutil"
	"time"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
)

var ExcludeContentType = []int{constant.HasReadReceipt}

// isServerGeneratedMsg 判定消息是否由服务端内部链路生成。
//
// 网关入口（internal/msggateway/message_handler.go SendMessage）已经把客户端消息的
// MsgFrom 固定成 UserMsgType，并强制 SendID 为连接身份，所以只有服务端的
// pkg/notification 发送器能带上 SysMsgType。判断"是不是系统通知"必须用这个可信字段，
// 不能用客户端自己填的 ContentType。
func isServerGeneratedMsg(msg *sdkws.MsgData) bool {
	return msg.MsgFrom == constant.SysMsgType
}

// isAimTeamServerMsg 判断是否为「AIM 团队」官方系统账号的服务端代发消息。
//
// 两个条件必须同时成立：
//  1. 发送者就是配置里的团队账号（share.aimTeamUserID，空串表示功能关闭）；
//  2. MsgFrom = SysMsgType，即由服务端内部链路构造，客户端 SendMsg 无法伪造。
//
// 该账号不放进 imAdminUserID，避免顺带获得管理接口权限。
func isAimTeamServerMsg(teamUserID string, data *sdkws.MsgData) bool {
	if data == nil {
		return false
	}
	teamID := strings.TrimSpace(teamUserID)
	if teamID == "" {
		return false
	}
	return data.SendID == teamID && isServerGeneratedMsg(data)
}

// isReservedNotificationContentType 表示该内容类型（1000-5000 通知区间）保留给服务端。
// 已读回执（2200）虽然是客户端发送，但语义上属于终端行为，单独放行。
func isReservedNotificationContentType(contentType int32) bool {
	if contentType == constant.HasReadReceipt {
		return false
	}
	return contentType >= constant.NotificationBegin && contentType <= constant.NotificationEnd
}

type Validator interface {
	validate(pb *msg.SendMsgReq) (bool, int32, string)
}

type MessageRevoked struct {
	RevokerID                   string `json:"revokerID"`
	RevokerRole                 int32  `json:"revokerRole"`
	ClientMsgID                 string `json:"clientMsgID"`
	RevokerNickname             string `json:"revokerNickname"`
	RevokeTime                  int64  `json:"revokeTime"`
	SourceMessageSendTime       int64  `json:"sourceMessageSendTime"`
	SourceMessageSendID         string `json:"sourceMessageSendID"`
	SourceMessageSenderNickname string `json:"sourceMessageSenderNickname"`
	SessionType                 int32  `json:"sessionType"`
	Seq                         uint32 `json:"seq"`
}

func (m *msgServer) messageVerification(ctx context.Context, data *msg.SendMsgReq) error {
	switch data.MsgData.SessionType {
	case constant.SingleChatType:
		// 通话记录（123/124）只能由服务端在通话终结后生成：
		// 客户端可以填任意 contentType 发单聊消息，若不在这里拦截，
		// 任何人都能伪造一条"你和他通过话"的记录写进对方会话。
		if msgcontent.IsCallRecord(data.MsgData.ContentType) && !isServerGeneratedMsg(data.MsgData) {
			return servererrs.ErrNoPermission.WrapMsg(
				"call record content type is reserved for server", "contentType", data.MsgData.ContentType)
		}
		if datautil.Contain(data.MsgData.SendID, m.config.Share.IMAdminUserID...) {
			return nil
		}
		// 「AIM 团队」官方系统账号：与普通用户之间不存在好友关系，但必须能向任意用户
		// 推送账号安全通知（注册欢迎、新设备登录、异常登录等）。这里只放行「服务端代发」
		// 的消息（MsgFrom=SysMsgType），客户端即使拿到 SendID 也无法伪造；
		// 同时不把该账号放进 imAdminUserID，避免顺带获得管理接口权限。
		if isAimTeamServerMsg(m.config.Share.AimTeamUserID, data.MsgData) {
			return nil
		}
		// 已读回执（2200）由终端发送、语义上只是状态同步，保持原有的放行行为。
		// 通知类内容类型则只有服务端内部链路可以发：客户端构造一条 contentType=1501 的
		// 单聊消息，既能跳过黑名单/好友校验，又会在对端渲染成系统提示，必须拒绝。
		if data.MsgData.ContentType == constant.HasReadReceipt {
			return nil
		}
		if isReservedNotificationContentType(data.MsgData.ContentType) {
			if isServerGeneratedMsg(data.MsgData) {
				return nil
			}
			return servererrs.ErrNoPermission.WrapMsg(
				"notification content type is reserved for server", "contentType", data.MsgData.ContentType)
		}
		// 官方账号（Official Accounts）：官方账号与用户之间不是好友关系，但必须能私聊。
		//   - 用户发给官方账号的传输身份：放行（继续走黑名单校验，用户仍可拉黑官方账号）。
		//   - 官方账号发给用户：只放行服务端代发（MsgFrom=SysMsgType），
		//     客户端即使知道 im_user_id 也无法伪造官方身份发消息。
		if m.officialAccounts != nil {
			senderOfficial := m.officialAccounts.IsOfficialIMUser(ctx, data.MsgData.SendID)
			recvOfficial := m.officialAccounts.IsOfficialIMUser(ctx, data.MsgData.RecvID)
			if recvOfficial && !senderOfficial {
				black, err := m.FriendLocalCache.IsBlack(ctx, data.MsgData.SendID, data.MsgData.RecvID)
				if err != nil {
					return err
				}
				if black {
					return servererrs.ErrBlockedByPeer.Wrap()
				}
				return nil
			}
			if senderOfficial && isServerGeneratedMsg(data.MsgData) {
				black, err := m.FriendLocalCache.IsBlack(ctx, data.MsgData.SendID, data.MsgData.RecvID)
				if err != nil {
					return err
				}
				if black {
					return servererrs.ErrBlockedByPeer.Wrap()
				}
				return nil
			}
		}
		if err := m.webhookBeforeSendSingleMsg(ctx, &m.config.WebhooksConfig.BeforeSendSingleMsg, data); err != nil {
			return err
		}
		black, err := m.FriendLocalCache.IsBlack(ctx, data.MsgData.SendID, data.MsgData.RecvID)
		if err != nil {
			return err
		}
		if black {
			return servererrs.ErrBlockedByPeer.Wrap()
		}
		if m.config.RpcConfig.FriendVerify {
			friend, err := m.FriendLocalCache.IsFriend(ctx, data.MsgData.SendID, data.MsgData.RecvID)
			if err != nil {
				return err
			}
			if !friend {
				return servererrs.ErrNotPeersFriend.Wrap()
			}
			return nil
		}
		return nil
	case constant.ReadGroupChatType:
		groupInfo, err := m.GroupLocalCache.GetGroupInfo(ctx, data.MsgData.GroupID)
		if err != nil {
			return err
		}
		if groupInfo.Status == constant.GroupStatusDismissed &&
			data.MsgData.ContentType != constant.GroupDismissedNotification {
			return servererrs.ErrDismissedAlready.Wrap()
		}
		// 群通话记录（123/124）只能由服务端在群通话终结后生成（MsgFrom=SysMsgType）：
		//   - 客户端伪造 → 拒绝（与单聊一致，不能凭空写一条"群通话记录"进群会话）；
		//   - 服务端生成 → 直接放行：发送者是发起者（可能已退群），不受群成员/禁言校验约束，
		//     消息可见性仍完全服从 AIM 现有群消息历史权限（谁能读群历史由群成员关系决定）。
		if msgcontent.IsCallRecord(data.MsgData.ContentType) {
			if !isServerGeneratedMsg(data.MsgData) {
				return servererrs.ErrNoPermission.WrapMsg(
					"call record content type is reserved for server", "contentType", data.MsgData.ContentType)
			}
			return nil
		}
		if groupInfo.GroupType == constant.SuperGroup {
			if data.MsgData.ContentType == constant.AtText {
				memberIDs, err := m.GroupLocalCache.GetGroupMemberIDMap(ctx, data.MsgData.GroupID)
				if err != nil {
					return err
				}
				memberInfo, err := m.GroupLocalCache.GetGroupMember(ctx, data.MsgData.GroupID, data.MsgData.SendID)
				if err != nil {
					if errs.ErrRecordNotFound.Is(err) {
						return servererrs.ErrNotInGroupYet.WrapMsg(err.Error())
					}
					return err
				}
				if err := verifyGroupAtTextMessage(data.MsgData, memberInfo.RoleLevel, memberIDs); err != nil {
					return err
				}
			}
			return nil
		}

		if datautil.Contain(data.MsgData.SendID, m.config.Share.IMAdminUserID...) {
			if data.MsgData.ContentType == constant.AtText {
				memberIDs, err := m.GroupLocalCache.GetGroupMemberIDMap(ctx, data.MsgData.GroupID)
				if err != nil {
					return err
				}
				if err := verifyGroupAtTextMessage(data.MsgData, 100, memberIDs); err != nil {
					return err
				}
			}
			return nil
		}
		// 同上：群通知（1500-1699）只能由服务端生成，客户端伪造会绕过成员/禁言校验。
		if isReservedNotificationContentType(data.MsgData.ContentType) {
			if isServerGeneratedMsg(data.MsgData) {
				return nil
			}
			return servererrs.ErrNoPermission.WrapMsg(
				"notification content type is reserved for server", "contentType", data.MsgData.ContentType)
		}
		memberIDs, err := m.GroupLocalCache.GetGroupMemberIDMap(ctx, data.MsgData.GroupID)
		if err != nil {
			return err
		}
		if _, ok := memberIDs[data.MsgData.SendID]; !ok {
			return servererrs.ErrNotInGroupYet.Wrap()
		}

		groupMemberInfo, err := m.GroupLocalCache.GetGroupMember(ctx, data.MsgData.GroupID, data.MsgData.SendID)
		if err != nil {
			if errs.ErrRecordNotFound.Is(err) {
				return servererrs.ErrNotInGroupYet.WrapMsg(err.Error())
			}
			return err
		}
		if err := verifyGroupAtTextMessage(data.MsgData, groupMemberInfo.RoleLevel, memberIDs); err != nil {
			return err
		}
		if groupMemberInfo.RoleLevel == constant.GroupOwner {
			return nil
		} else {
			if groupMemberInfo.MuteEndTime >= time.Now().UnixMilli() {
				return servererrs.ErrMutedInGroup.Wrap()
			}
			if groupInfo.Status == constant.GroupStatusMuted && groupMemberInfo.RoleLevel != constant.GroupAdmin {
				return servererrs.ErrMutedGroup.Wrap()
			}
		}
		return nil
	default:
		return nil
	}
}

func (m *msgServer) encapsulateMsgData(msg *sdkws.MsgData) {
	msg.ServerMsgID = GetMsgID(msg.SendID)
	if msg.SendTime == 0 {
		msg.SendTime = timeutil.GetCurrentTimestampByMill()
	}
	// 网关链路不会填 MsgFrom，proto3 默认值 0 落库后与 HTTP 链路的
	// UserMsgType(100) 不一致，客户端无法统一判断消息来源。缺省按用户消息补齐，
	// 系统通知等显式带 200 的消息不受影响。
	if msg.MsgFrom == 0 {
		msg.MsgFrom = constant.UserMsgType
	}
	switch msg.ContentType {
	case constant.Text:
		fallthrough
	case constant.Picture:
		fallthrough
	case constant.Voice:
		fallthrough
	case constant.Video:
		fallthrough
	case constant.File:
		fallthrough
	case constant.AtText:
		fallthrough
	case constant.Merger:
		fallthrough
	case constant.Card:
		fallthrough
	case constant.Location:
		fallthrough
	case constant.Custom:
		fallthrough
	case constant.Quote:
	case constant.Revoke:
		datautil.SetSwitchFromOptions(msg.Options, constant.IsUnreadCount, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsOfflinePush, false)
	case constant.HasReadReceipt:
		datautil.SetSwitchFromOptions(msg.Options, constant.IsConversationUpdate, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsSenderConversationUpdate, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsUnreadCount, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsOfflinePush, false)
	case constant.Typing:
		datautil.SetSwitchFromOptions(msg.Options, constant.IsHistory, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsPersistent, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsSenderSync, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsConversationUpdate, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsSenderConversationUpdate, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsUnreadCount, false)
		datautil.SetSwitchFromOptions(msg.Options, constant.IsOfflinePush, false)
	}
}

// GetMsgID 生成服务端消息主键 server_msg_id。
// AIM ID Standard 1.0：统一 UUIDv7（32 位小写十六进制、毫秒时间有序、62 位随机不可预测）。
// 旧实现是 MD5(时间字符串 + 发送者 + 随机数)：既不能按 ID 粗略排序，也无法从 ID 定位写入时间。
// sendID 仅为兼容既有调用签名保留，不再参与生成（避免把用户信息编码进主键）。
func GetMsgID(sendID string) string {
	return idgen.New()
}

func (m *msgServer) modifyMessageByUserMessageReceiveOpt(ctx context.Context, userID, conversationID string, sessionType int, pb *msg.SendMsgReq) (bool, error) {
	opt, err := m.UserLocalCache.GetUserGlobalMsgRecvOpt(ctx, userID)
	if err != nil {
		return false, err
	}
	switch opt {
	case constant.ReceiveMessage:
	case constant.NotReceiveMessage:
		return false, nil
	case constant.ReceiveNotNotifyMessage:
		if pb.MsgData.Options == nil {
			pb.MsgData.Options = make(map[string]bool, 10)
		}
		datautil.SetSwitchFromOptions(pb.MsgData.Options, constant.IsOfflinePush, false)
		return true, nil
	}
	singleOpt, err := m.ConversationLocalCache.GetSingleConversationRecvMsgOpt(ctx, userID, conversationID)
	if errs.ErrRecordNotFound.Is(err) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	switch singleOpt {
	case constant.ReceiveMessage:
		return true, nil
	case constant.NotReceiveMessage:
		if datautil.Contain(int(pb.MsgData.ContentType), ExcludeContentType...) {
			return true, nil
		}
		return false, nil
	case constant.ReceiveNotNotifyMessage:
		if pb.MsgData.Options == nil {
			pb.MsgData.Options = make(map[string]bool, 10)
		}
		datautil.SetSwitchFromOptions(pb.MsgData.Options, constant.IsOfflinePush, false)
		return true, nil
	}
	return true, nil
}
