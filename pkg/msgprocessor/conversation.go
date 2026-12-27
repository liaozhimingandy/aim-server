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

package msgprocessor

import (
	"aim/aim-server/pkg/common/convid"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
	"google.golang.org/protobuf/proto"
)

// IsGroupConversationID 判断群会话 ID（写群 g_ / 读群 sg_）。
func IsGroupConversationID(conversationID string) bool {
	return convid.IsGroup(conversationID)
}

func GetNotificationConversationIDByMsg(msg *sdkws.MsgData) string {
	switch msg.SessionType {
	case constant.SingleChatType:
		return convid.Notification(msg.SendID, msg.RecvID)
	case constant.WriteGroupChatType, constant.ReadGroupChatType:
		return convid.NotificationGroup(msg.GroupID)
	case constant.NotificationChatType:
		return convid.Notification(msg.SendID, msg.RecvID)
	}
	return ""
}

func GetChatConversationIDByMsg(msg *sdkws.MsgData) string {
	switch msg.SessionType {
	case constant.SingleChatType:
		return convid.Single(msg.SendID, msg.RecvID)
	case constant.WriteGroupChatType:
		return convid.GroupShort(msg.GroupID)
	case constant.ReadGroupChatType:
		return convid.Group(msg.GroupID)
	case constant.NotificationChatType:
		return convid.SingleNotification(msg.SendID, msg.RecvID)
	}

	return ""
}

func GetConversationIDByMsg(msg *sdkws.MsgData) string {
	options := Options(msg.Options)
	switch msg.SessionType {
	case constant.SingleChatType:
		if !options.IsNotNotification() {
			return convid.Notification(msg.SendID, msg.RecvID)
		}
		return convid.Single(msg.SendID, msg.RecvID) // single chat
	case constant.WriteGroupChatType:
		if !options.IsNotNotification() {
			return convid.NotificationGroup(msg.GroupID) // group chat
		}
		return convid.GroupShort(msg.GroupID) // group chat
	case constant.ReadGroupChatType:
		if !options.IsNotNotification() {
			return convid.NotificationGroup(msg.GroupID) // super group chat
		}
		return convid.Group(msg.GroupID) // super group chat
	case constant.NotificationChatType:
		if !options.IsNotNotification() {
			return convid.Notification(msg.SendID, msg.RecvID)
		}
		return convid.SingleNotification(msg.SendID, msg.RecvID)
	}
	return ""
}

func GetConversationIDBySessionType(sessionType int, ids ...string) string {
	if len(ids) > 2 || len(ids) < 1 {
		return ""
	}
	switch sessionType {
	case constant.SingleChatType:
		if len(ids) != 2 {
			return ""
		}
		return convid.Single(ids[0], ids[1]) // single chat
	case constant.WriteGroupChatType:
		return convid.GroupShort(ids[0]) // group chat
	case constant.ReadGroupChatType:
		return convid.Group(ids[0]) // super group chat
	case constant.NotificationChatType:
		if len(ids) != 2 {
			return ""
		}
		return convid.SingleNotification(ids[0], ids[1]) // server notification chat
	}
	return ""
}

func IsNotification(conversationID string) bool {
	return convid.IsNotification(conversationID)
}

func IsNotificationByMsg(msg *sdkws.MsgData) bool {
	return !Options(msg.Options).IsNotNotification()
}

type MsgBySeq []*sdkws.MsgData

func (s MsgBySeq) Len() int {
	return len(s)
}

func (s MsgBySeq) Less(i, j int) bool {
	return s[i].Seq < s[j].Seq
}

func (s MsgBySeq) Swap(i, j int) {
	s[i], s[j] = s[j], s[i]
}

func Pb2String(pb proto.Message) (string, error) {
	s, err := proto.Marshal(pb)
	if err != nil {
		return "", errs.Wrap(err)
	}
	return string(s), nil
}

func String2Pb(s string, pb proto.Message) error {
	return proto.Unmarshal([]byte(s), pb)
}
