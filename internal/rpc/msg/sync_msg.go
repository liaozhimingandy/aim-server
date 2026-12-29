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
	"context"
	"strings"

	"aim/aim-server/pkg/authverify"
	"aim/aim-server/pkg/common/convid"
	"aim/aim-server/pkg/msgprocessor"
	"aim/aim-server/pkg/util/conversationutil"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/utils/datautil"
	"github.com/aim-im/aim-tools/utils/timeutil"
)

// maxNotificationPullCount 限制单次通知会话拉取展开的最大 Seq 数量。
const maxNotificationPullCount int64 = 1000

// repairMissingGroupConversation 修复群成员缺失会话行导致 PullMessageBySeqs 整段失败的问题：
// 历史数据或人工调整群成员后可能只剩 im_message 而没有对应 sg_<groupID> 的 im_conversation，
// 客户端收到推送后回拉消息时 GetConversation 返回 not found，消息便无法同步到本地。
// 仅对确实是该群成员的请求者补建自己的会话行，并把 max_seq 对齐到群当前最大 Seq。
func (m *msgServer) repairMissingGroupConversation(ctx context.Context, userID, conversationID string) bool {
	if !strings.HasPrefix(conversationID, "sg_") {
		return false
	}
	groupID := strings.TrimPrefix(conversationID, "sg_")
	if groupID == "" {
		return false
	}
	memberIDs, err := m.GroupLocalCache.GetGroupMemberIDs(ctx, groupID)
	if err != nil {
		log.ZWarn(ctx, "repair group conversation: load members failed", err,
			"conversationID", conversationID, "userID", userID)
		return false
	}
	if !datautil.Contain(userID, memberIDs...) {
		return false
	}
	if err := m.conversationClient.CreateGroupChatConversations(ctx, groupID, []string{userID}); err != nil {
		log.ZWarn(ctx, "repair group conversation: create conversation failed", err,
			"conversationID", conversationID, "userID", userID)
		return false
	}
	if maxSeq, err := m.MsgDatabase.GetMaxSeq(ctx, conversationID); err == nil && maxSeq > 0 {
		if err := m.conversationClient.SetConversationMaxSeq(ctx, conversationID, []string{userID}, maxSeq); err != nil {
			log.ZWarn(ctx, "repair group conversation: set max seq failed", err,
				"conversationID", conversationID, "userID", userID, "maxSeq", maxSeq)
		}
	} else if err != nil {
		log.ZWarn(ctx, "repair group conversation: load max seq failed", err,
			"conversationID", conversationID, "userID", userID)
	}
	log.ZInfo(ctx, "repair group conversation success", "conversationID", conversationID, "userID", userID)
	return true
}

// effectiveUserMaxSeq 计算拉取消息时允许读取的 seq 上限。
// 群成员仍在群内时，旧版 im_conversation.max_seq / seq_user.max_seq 可能是历史遗留的较小值，
// 不能拿它们截断当前可拉取范围，否则客户端回拉新消息会得到 "seq end < begin" 而卡在旧进度。
// 只有已退群/被移出的成员才继续使用会话上的 max_seq 作为上限。
func (m *msgServer) effectiveUserMaxSeq(ctx context.Context, userID, conversationID string, fallback int64) int64 {
	if !strings.HasPrefix(conversationID, "sg_") {
		return fallback
	}
	groupID := strings.TrimPrefix(conversationID, "sg_")
	if groupID == "" {
		return fallback
	}
	memberIDs, err := m.GroupLocalCache.GetGroupMemberIDs(ctx, groupID)
	if err == nil && datautil.Contain(userID, memberIDs...) {
		return 0
	}
	return fallback
}

// checkConversationReadAccess 校验 userID 是否有权读取指定会话（含通知会话）的消息。
// 仅信任服务端认证上下文推导出的 userID，绝不信任客户端可伪造的会话 ID。
func (m *msgServer) checkConversationReadAccess(ctx context.Context, userID, conversationID string) bool {
	if !conversationutil.IsNotificationConversationID(conversationID) {
		if _, err := m.ConversationLocalCache.GetConversation(ctx, userID, conversationID); err == nil {
			return true
		} else if !errs.ErrRecordNotFound.Is(err) || !m.repairMissingGroupConversation(ctx, userID, conversationID) {
			return false
		}
		_, err := m.ConversationLocalCache.GetConversation(ctx, userID, conversationID)
		return err == nil
	}
	rest := strings.TrimPrefix(conversationID, "n_")
	if rest == "" {
		return false
	}
	if a, b, ok := convid.SplitSingle("si_" + rest); ok {
		return userID == a || userID == b
	}
	// 群通知会话 n_<groupID>：仅当前群成员可读。
	memberIDs, err := m.GroupLocalCache.GetGroupMemberIDs(ctx, rest)
	if err != nil {
		log.ZWarn(ctx, "check group notification access: load members failed", err,
			"conversationID", conversationID, "userID", userID)
		return false
	}
	return datautil.Contain(userID, memberIDs...)
}

func (m *msgServer) PullMessageBySeqs(ctx context.Context, req *sdkws.PullMessageBySeqsReq) (*sdkws.PullMessageBySeqsResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, m.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	resp := &sdkws.PullMessageBySeqsResp{}
	resp.Msgs = make(map[string]*sdkws.PullMsgs)
	resp.NotificationMsgs = make(map[string]*sdkws.PullMsgs)
	for _, seq := range req.SeqRanges {
		if !msgprocessor.IsNotification(seq.ConversationID) {
			conversation, err := m.ConversationLocalCache.GetConversation(ctx, req.UserID, seq.ConversationID)
			if err != nil {
				if errs.ErrRecordNotFound.Is(err) && m.repairMissingGroupConversation(ctx, req.UserID, seq.ConversationID) {
					conversation, err = m.conversationClient.GetConversation(ctx, seq.ConversationID, req.UserID)
				}
				if err != nil {
					log.ZError(ctx, "GetConversation error", err, "conversationID", seq.ConversationID)
					continue
				}
			}
			userMaxSeq := m.effectiveUserMaxSeq(ctx, req.UserID, seq.ConversationID, conversation.MaxSeq)
			minSeq, maxSeq, msgs, err := m.MsgDatabase.GetMsgBySeqsRange(ctx, req.UserID, seq.ConversationID,
				seq.Begin, seq.End, seq.Num, userMaxSeq)
			if err != nil {
				log.ZWarn(ctx, "GetMsgBySeqsRange error", err, "conversationID", seq.ConversationID, "seq", seq)
				continue
			}
			var isEnd bool
			switch req.Order {
			case sdkws.PullOrder_PullOrderAsc:
				isEnd = maxSeq <= seq.End
			case sdkws.PullOrder_PullOrderDesc:
				isEnd = seq.Begin <= minSeq
			}
			if len(msgs) == 0 {
				log.ZWarn(ctx, "not have msgs", nil, "conversationID", seq.ConversationID, "seq", seq)
				continue
			}
			resp.Msgs[seq.ConversationID] = &sdkws.PullMsgs{Msgs: msgs, IsEnd: isEnd}
		} else {
			// 通知会话按 Seq 展开查询，必须限制单次范围，避免超大区间导致内存与查询爆炸。
			start := seq.Begin
			if start < 1 {
				start = 1
			}
			end := seq.End
			if end < start {
				continue
			}
			if seq.Num > 0 && end-start+1 > int64(seq.Num) {
				end = start + int64(seq.Num) - 1
			}
			if maxEnd := start + maxNotificationPullCount - 1; end > maxEnd {
				end = maxEnd
			}
			seqs := make([]int64, 0, end-start+1)
			for i := start; i <= end; i++ {
				seqs = append(seqs, i)
			}
			minSeq, maxSeq, notificationMsgs, err := m.MsgDatabase.GetMsgBySeqs(ctx, req.UserID, seq.ConversationID, seqs)
			if err != nil {
				log.ZWarn(ctx, "GetMsgBySeqs error", err, "conversationID", seq.ConversationID, "seq", seq)

				continue
			}
			var isEnd bool
			switch req.Order {
			case sdkws.PullOrder_PullOrderAsc:
				isEnd = maxSeq <= seq.End
			case sdkws.PullOrder_PullOrderDesc:
				isEnd = seq.Begin <= minSeq
			}
			if len(notificationMsgs) == 0 {
				log.ZWarn(ctx, "not have notificationMsgs", nil, "conversationID", seq.ConversationID, "seq", seq)

				continue
			}
			resp.NotificationMsgs[seq.ConversationID] = &sdkws.PullMsgs{Msgs: notificationMsgs, IsEnd: isEnd}
		}
	}
	return resp, nil
}

func (m *msgServer) GetSeqMessage(ctx context.Context, req *msg.GetSeqMessageReq) (*msg.GetSeqMessageResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, m.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	resp := &msg.GetSeqMessageResp{
		Msgs:             make(map[string]*sdkws.PullMsgs),
		NotificationMsgs: make(map[string]*sdkws.PullMsgs),
	}
	for _, conv := range req.Conversations {
		if conv == nil {
			continue
		}
		// 旧实现直接按 conversationID 查消息，非会话成员只要猜到群会话 ID 就能越权读取群历史。
		if !m.checkConversationReadAccess(ctx, req.UserID, conv.ConversationID) {
			continue
		}
		isEnd, endSeq, msgs, err := m.MsgDatabase.GetMessagesBySeqWithBounds(ctx, req.UserID, conv.ConversationID, conv.Seqs, req.GetOrder())
		if err != nil {
			return nil, err
		}
		var pullMsgs *sdkws.PullMsgs
		if ok := false; conversationutil.IsNotificationConversationID(conv.ConversationID) {
			pullMsgs, ok = resp.NotificationMsgs[conv.ConversationID]
			if !ok {
				pullMsgs = &sdkws.PullMsgs{}
				resp.NotificationMsgs[conv.ConversationID] = pullMsgs
			}
		} else {
			pullMsgs, ok = resp.Msgs[conv.ConversationID]
			if !ok {
				pullMsgs = &sdkws.PullMsgs{}
				resp.Msgs[conv.ConversationID] = pullMsgs
			}
		}
		pullMsgs.Msgs = append(pullMsgs.Msgs, msgs...)
		pullMsgs.IsEnd = isEnd
		pullMsgs.EndSeq = endSeq
	}
	return resp, nil
}

func (m *msgServer) GetMaxSeq(ctx context.Context, req *sdkws.GetMaxSeqReq) (*sdkws.GetMaxSeqResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, m.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	conversationIDs, err := m.ConversationLocalCache.GetConversationIDs(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	allConversationIDs := make([]string, 0, len(conversationIDs)*2+1)
	allConversationIDs = append(allConversationIDs, conversationIDs...)
	for _, conversationID := range conversationIDs {
		allConversationIDs = append(allConversationIDs, conversationutil.GetNotificationConversationIDByConversationID(conversationID))
	}
	allConversationIDs = append(allConversationIDs, conversationutil.GetSelfNotificationConversationID(req.UserID))
	log.ZDebug(ctx, "GetMaxSeq", "conversationIDs", allConversationIDs)
	maxSeqs, err := m.MsgDatabase.GetMaxSeqs(ctx, allConversationIDs)
	if err != nil {
		log.ZWarn(ctx, "GetMaxSeqs error", err, "conversationIDs", allConversationIDs, "maxSeqs", maxSeqs)
		return nil, err
	}
	// avoid pulling messages from sessions with a large number of max seq values of 0
	for conversationID, seq := range maxSeqs {
		if seq == 0 {
			delete(maxSeqs, conversationID)
		}
	}
	resp := new(sdkws.GetMaxSeqResp)
	resp.MaxSeqs = maxSeqs
	return resp, nil
}

func (m *msgServer) SearchMessage(ctx context.Context, req *msg.SearchMessageReq) (resp *msg.SearchMessageResp, err error) {
	// var chatLogs []*sdkws.MsgData
	var chatLogs []*msg.SearchedMsgData
	var total int64
	resp = &msg.SearchMessageResp{}
	if total, chatLogs, err = m.MsgDatabase.SearchMessage(ctx, req); err != nil {
		return nil, err
	}

	var (
		sendIDs  []string
		recvIDs  []string
		groupIDs []string
		sendMap  = make(map[string]string)
		recvMap  = make(map[string]string)
		groupMap = make(map[string]*sdkws.GroupInfo)
	)

	for _, chatLog := range chatLogs {
		if chatLog.MsgData.SenderNickname == "" {
			sendIDs = append(sendIDs, chatLog.MsgData.SendID)
		}
		switch chatLog.MsgData.SessionType {
		case constant.SingleChatType, constant.NotificationChatType:
			recvIDs = append(recvIDs, chatLog.MsgData.RecvID)
		case constant.WriteGroupChatType, constant.ReadGroupChatType:
			groupIDs = append(groupIDs, chatLog.MsgData.GroupID)
		}
	}

	// Retrieve sender and receiver information
	if len(sendIDs) != 0 {
		sendInfos, err := m.UserLocalCache.GetUsersInfo(ctx, sendIDs)
		if err != nil {
			return nil, err
		}
		for _, sendInfo := range sendInfos {
			sendMap[sendInfo.UserID] = sendInfo.Nickname
		}
	}

	if len(recvIDs) != 0 {
		recvInfos, err := m.UserLocalCache.GetUsersInfo(ctx, recvIDs)
		if err != nil {
			return nil, err
		}
		for _, recvInfo := range recvInfos {
			recvMap[recvInfo.UserID] = recvInfo.Nickname
		}
	}

	// Retrieve group information including member counts
	if len(groupIDs) != 0 {
		groupInfos, err := m.GroupLocalCache.GetGroupInfos(ctx, groupIDs)
		if err != nil {
			return nil, err
		}
		for _, groupInfo := range groupInfos {
			groupMap[groupInfo.GroupID] = groupInfo
			// Get actual member count
			memberIDs, err := m.GroupLocalCache.GetGroupMemberIDs(ctx, groupInfo.GroupID)
			if err == nil {
				groupInfo.MemberCount = uint32(len(memberIDs)) // Update the member count with actual number
			}
		}
	}

	// Construct response with updated information
	for _, chatLog := range chatLogs {
		pbchatLog := &msg.ChatLog{}
		datautil.CopyStructFields(pbchatLog, chatLog.MsgData)
		pbchatLog.SendTime = chatLog.MsgData.SendTime
		pbchatLog.CreateTime = chatLog.MsgData.CreateTime
		if chatLog.MsgData.SenderNickname == "" {
			pbchatLog.SenderNickname = sendMap[chatLog.MsgData.SendID]
		}
		switch chatLog.MsgData.SessionType {
		case constant.SingleChatType, constant.NotificationChatType:
			pbchatLog.RecvNickname = recvMap[chatLog.MsgData.RecvID]
		case constant.ReadGroupChatType:
			groupInfo := groupMap[chatLog.MsgData.GroupID]
			if groupInfo == nil {
				// 群已解散或缓存缺失时仍返回消息本身，只是不补充群信息。
				break
			}
			pbchatLog.SenderFaceURL = groupInfo.FaceURL
			pbchatLog.GroupMemberCount = groupInfo.MemberCount // Reflects actual member count
			pbchatLog.RecvID = groupInfo.GroupID
			pbchatLog.GroupName = groupInfo.GroupName
			pbchatLog.GroupOwner = groupInfo.OwnerUserID
			pbchatLog.GroupType = groupInfo.GroupType
		}
		searchChatLog := &msg.SearchChatLog{ChatLog: pbchatLog, IsRevoked: chatLog.IsRevoked}

		resp.ChatLogs = append(resp.ChatLogs, searchChatLog)
	}
	resp.ChatLogsNum = int32(total)
	return resp, nil
}

func (m *msgServer) GetServerTime(ctx context.Context, _ *msg.GetServerTimeReq) (*msg.GetServerTimeResp, error) {
	return &msg.GetServerTimeResp{ServerTime: timeutil.GetCurrentTimestampByMill()}, nil
}

func (m *msgServer) GetLastMessage(ctx context.Context, req *msg.GetLastMessageReq) (*msg.GetLastMessageResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, m.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	// 过滤掉不属于当前用户的会话，避免仅凭会话 ID 读取他人最后一条消息。
	allowed := make([]string, 0, len(req.ConversationIDs))
	for _, conversationID := range req.ConversationIDs {
		if m.checkConversationReadAccess(ctx, req.UserID, conversationID) {
			allowed = append(allowed, conversationID)
		}
	}
	msgs, err := m.MsgDatabase.GetLastMessage(ctx, allowed, req.UserID)
	if err != nil {
		return nil, err
	}
	return &msg.GetLastMessageResp{Msgs: msgs}, nil
}
