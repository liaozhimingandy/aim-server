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
	"time"

	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/common/prommetrics"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/msgprocessor"
	"aim/aim-server/pkg/util/conversationutil"
	"github.com/aim-im/aim-protocol/constant"
	pbconversation "github.com/aim-im/aim-protocol/conversation"
	pbmsg "github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-protocol/wrapperspb"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/utils/datautil"
)

const (
	idempotencyWaitAttempts = 8
	idempotencyWaitInterval = 100 * time.Millisecond
)

func (m *msgServer) reserveIdempotency(ctx context.Context, conversationID string, msg *sdkws.MsgData) (dupResp *pbmsg.SendMsgResp, err error) {
	// 服务端 API 代发消息（MsgFrom=SysMsgType）的 ClientMsgID 由服务端按发送者生成，
	// 不具备客户端重试语义，跳过幂等检查，避免把不同业务消息误判为重复。
	// 通话记录消息是例外：它的 ClientMsgID 由 call_id 派生，必须靠幂等记录保证
	// 「同一通话只有一条消息」，否则 RTC 侧重试会产生重复记录。
	if msg.MsgFrom == constant.SysMsgType && !msgcontent.IsCallRecord(msg.ContentType) {
		return nil, nil
	}
	record, created, err := m.MsgDatabase.ReserveMsgIdempotency(ctx, conversationID, msg)
	if err != nil {
		log.ZError(ctx, "reserve msg idempotency failed", err, "conversationID", conversationID,
			"clientMsgID", msg.ClientMsgID, "serverMsgID", msg.ServerMsgID)
		return nil, errs.WrapMsg(err, "reserve msg idempotency failed", "clientMsgID", msg.ClientMsgID)
	}
	if created {
		return nil, nil
	}
	// RESERVED 表示首个请求尚未生产成功，此时不能向客户端返回“成功”，
	// 否则 Kafka 生产失败会造成消息静默丢失。先短暂等待在途请求推进状态，
	// 仍未完成则返回可重试错误，让客户端用同一 ClientMsgID 重试。
	if record.Status == model.MsgIdempotencyStatusReserved {
		for i := 0; i < idempotencyWaitAttempts; i++ {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(idempotencyWaitInterval):
			}
			latest, gerr := m.MsgDatabase.GetMsgIdempotency(ctx, conversationID, msg)
			if gerr != nil {
				log.ZWarn(ctx, "read idempotency while waiting failed", gerr,
					"conversationID", conversationID, "clientMsgID", msg.ClientMsgID)
				break
			}
			if latest == nil {
				break
			}
			record = latest
			if record.Status != model.MsgIdempotencyStatusReserved {
				break
			}
		}
	}
	if record.Status == model.MsgIdempotencyStatusReserved {
		log.ZWarn(ctx, "duplicate request while reservation in progress, ask client to retry", nil,
			"conversationID", conversationID, "clientMsgID", msg.ClientMsgID, "serverMsgID", record.ServerMsgID)
		return nil, errs.New("message with the same clientMsgID is still being processed, retry later",
			"clientMsgID", msg.ClientMsgID)
	}
	log.ZInfo(ctx, "duplicate client msg id, return original result", "conversationID", conversationID,
		"clientMsgID", msg.ClientMsgID, "originServerMsgID", record.ServerMsgID, "originSeq", record.Seq,
		"status", record.Status)
	return &pbmsg.SendMsgResp{
		ServerMsgID: record.ServerMsgID,
		ClientMsgID: msg.ClientMsgID,
		SendTime:    record.SendTime,
	}, nil
}

// releaseIdempotency 在 Kafka 生产失败后释放本次 RESERVED 占位，避免记录永久卡住、
// 以及客户端重试时被误判为“已成功”。
func (m *msgServer) releaseIdempotency(ctx context.Context, conversationID string, msg *sdkws.MsgData) {
	if msg.MsgFrom == constant.SysMsgType && !msgcontent.IsCallRecord(msg.ContentType) {
		return
	}
	if err := m.MsgDatabase.ReleaseMsgIdempotency(ctx, conversationID, msg); err != nil {
		log.ZWarn(ctx, "release msg idempotency failed", err, "conversationID", conversationID,
			"clientMsgID", msg.ClientMsgID)
	}
}

func (m *msgServer) SendMsg(ctx context.Context, req *pbmsg.SendMsgReq) (*pbmsg.SendMsgResp, error) {
	if req.MsgData != nil {
		m.encapsulateMsgData(req.MsgData)
		if err := msgcontent.Validate(req.MsgData.ContentType, req.MsgData.Content); err != nil {
			return nil, errs.ErrArgs.WrapMsg(err.Error())
		}
		// 阅后即焚：在投递前定死生命周期快照（服务端权威），并把一次性查看的真实正文挪进保险箱。
		snapshot, stashed, err := m.prepareEphemeral(ctx, req.MsgData)
		if err != nil {
			return nil, err
		}
		var resp *pbmsg.SendMsgResp
		switch req.MsgData.SessionType {
		case constant.SingleChatType:
			resp, err = m.sendMsgSingleChat(ctx, req)
		case constant.NotificationChatType:
			resp, err = m.sendMsgNotification(ctx, req)
		case constant.ReadGroupChatType:
			resp, err = m.sendMsgGroupChat(ctx, req)
		default:
			return nil, errs.ErrArgs.WrapMsg("unknown sessionType")
		}
		if err != nil {
			return nil, err
		}
		if snapshot != nil {
			m.persistEphemeral(ctx, req.MsgData, snapshot, stashed)
		}
		return resp, nil
	}
	return nil, errs.ErrArgs.WrapMsg("msgData is nil")
}

func (m *msgServer) sendMsgGroupChat(ctx context.Context, req *pbmsg.SendMsgReq) (resp *pbmsg.SendMsgResp, err error) {
	if err = m.messageVerification(ctx, req); err != nil {
		prommetrics.GroupChatMsgProcessFailedCounter.Inc()
		return nil, err
	}

	if err = m.webhookBeforeSendGroupMsg(ctx, &m.config.WebhooksConfig.BeforeSendGroupMsg, req); err != nil {
		return nil, err
	}
	if err := m.webhookBeforeMsgModify(ctx, &m.config.WebhooksConfig.BeforeMsgModify, req); err != nil {
		return nil, err
	}
	convID := msgprocessor.GetConversationIDByMsg(req.MsgData)
	if dupResp, derr := m.reserveIdempotency(ctx, convID, req.MsgData); derr != nil {
		return nil, derr
	} else if dupResp != nil {
		return dupResp, nil
	}
	err = m.MsgDatabase.MsgToMQ(ctx, conversationutil.GenConversationUniqueKeyForGroup(req.MsgData.GroupID), req.MsgData)
	if err != nil {
		m.releaseIdempotency(ctx, convID, req.MsgData)
		return nil, err
	}
	if req.MsgData.ContentType == constant.AtText {
		go m.setConversationAtInfo(ctx, req.MsgData)
	}

	m.webhookAfterSendGroupMsg(ctx, &m.config.WebhooksConfig.AfterSendGroupMsg, req)
	prommetrics.GroupChatMsgProcessSuccessCounter.Inc()
	resp = &pbmsg.SendMsgResp{}
	resp.SendTime = req.MsgData.SendTime
	resp.ServerMsgID = req.MsgData.ServerMsgID
	resp.ClientMsgID = req.MsgData.ClientMsgID
	return resp, nil
}

func (m *msgServer) setConversationAtInfo(nctx context.Context, msg *sdkws.MsgData) {

	log.ZDebug(nctx, "setConversationAtInfo", "msg", msg)

	defer func() {
		if r := recover(); r != nil {
			log.ZPanic(nctx, "setConversationAtInfo Panic", errs.ErrPanic(r))
		}
	}()

	ctx := mcontext.NewCtx("@@@" + mcontext.GetOperationID(nctx))

	var atUserID []string

	conversation := &pbconversation.ConversationReq{
		ConversationID:   msgprocessor.GetConversationIDByMsg(msg),
		ConversationType: msg.SessionType,
		GroupID:          msg.GroupID,
	}
	memberUserIDList, err := m.GroupLocalCache.GetGroupMemberIDs(ctx, msg.GroupID)
	if err != nil {
		log.ZWarn(ctx, "GetGroupMemberIDs", err)
		return
	}

	tagAll := datautil.Contain(constant.AtAllString, msg.AtUserIDList...)
	if tagAll {

		memberUserIDList = datautil.DeleteElems(memberUserIDList, msg.SendID)

		atUserID = datautil.Single([]string{constant.AtAllString}, msg.AtUserIDList)

		if len(atUserID) == 0 { // just @everyone
			conversation.GroupAtType = &wrapperspb.Int32Value{Value: constant.AtAll}
		} else { // @Everyone and @other people
			conversation.GroupAtType = &wrapperspb.Int32Value{Value: constant.AtAllAtMe}
			atUserID = datautil.SliceIntersectFuncs(atUserID, memberUserIDList, func(a string) string { return a }, func(b string) string {
				return b
			})
			if err := m.conversationClient.SetConversations(ctx, atUserID, conversation); err != nil {
				log.ZWarn(ctx, "SetConversations", err, "userID", atUserID, "conversation", conversation)
			}
			memberUserIDList = datautil.Single(atUserID, memberUserIDList)
		}

		conversation.GroupAtType = &wrapperspb.Int32Value{Value: constant.AtAll}
		if err := m.conversationClient.SetConversations(ctx, memberUserIDList, conversation); err != nil {
			log.ZWarn(ctx, "SetConversations", err, "userID", memberUserIDList, "conversation", conversation)
		}

		return
	}
	atUserID = datautil.SliceIntersectFuncs(msg.AtUserIDList, memberUserIDList, func(a string) string { return a }, func(b string) string {
		return b
	})
	atUserID = datautil.DeleteElems(atUserID, msg.SendID)
	conversation.GroupAtType = &wrapperspb.Int32Value{Value: constant.AtMe}

	if err := m.conversationClient.SetConversations(ctx, atUserID, conversation); err != nil {
		log.ZWarn(ctx, "SetConversations", err, atUserID, conversation)
	}
}

func (m *msgServer) sendMsgNotification(ctx context.Context, req *pbmsg.SendMsgReq) (resp *pbmsg.SendMsgResp, err error) {
	// 通知会话（sessionType=4）历史上不做任何校验：任意用户可以直接往这里写一条
	// 记录，对端拉历史时会看到"系统通知"。只允许服务端内部发送器（MsgFrom=SysMsgType）
	// 或管理员账号写入；网关侧同时也禁止客户端使用 sessionType=4。
	if !isServerGeneratedMsg(req.MsgData) && !m.isAdminUserID(req.MsgData.SendID) {
		return nil, servererrs.ErrNoPermission.WrapMsg("notification session can only be written by server")
	}
	convID := msgprocessor.GetConversationIDByMsg(req.MsgData)
	if dupResp, derr := m.reserveIdempotency(ctx, convID, req.MsgData); derr != nil {
		return nil, derr
	} else if dupResp != nil {
		return dupResp, nil
	}
	if err := m.MsgDatabase.MsgToMQ(ctx, conversationutil.GenConversationUniqueKeyForSingle(req.MsgData.SendID, req.MsgData.RecvID), req.MsgData); err != nil {
		m.releaseIdempotency(ctx, convID, req.MsgData)
		return nil, err
	}
	resp = &pbmsg.SendMsgResp{
		ServerMsgID: req.MsgData.ServerMsgID,
		ClientMsgID: req.MsgData.ClientMsgID,
		SendTime:    req.MsgData.SendTime,
	}
	return resp, nil
}

func (m *msgServer) sendMsgSingleChat(ctx context.Context, req *pbmsg.SendMsgReq) (resp *pbmsg.SendMsgResp, err error) {
	if err := m.messageVerification(ctx, req); err != nil {
		return nil, err
	}
	isSend := true
	isNotification := msgprocessor.IsNotificationByMsg(req.MsgData)
	// 通话记录消息由服务端在通话终结后生成，用户是被动接收方：
	// 不能因为被叫关闭了会话接收/免打扰就把自己的通话历史丢掉，
	// 也不能因为通话期间刚被拉黑就让双方都看不到这条记录（关系在 start_call 已校验）。
	isCallRecord := isServerGeneratedMsg(req.MsgData) && msgcontent.IsCallRecord(req.MsgData.ContentType)
	if !isNotification && !isCallRecord {
		// 非好友私聊统一在这里做陌生人消息策略校验：WebSocket 与 HTTP send_msg
		// 最终都走 SendMsg → sendMsgSingleChat，因此无法绕过。
		if err := m.checkStrangerMsgPermission(ctx, req.MsgData); err != nil {
			prommetrics.SingleChatMsgProcessFailedCounter.Inc()
			return nil, err
		}
		isSend, err = m.modifyMessageByUserMessageReceiveOpt(
			ctx,
			req.MsgData.RecvID,
			conversationutil.GenConversationIDForSingle(req.MsgData.SendID, req.MsgData.RecvID),
			constant.SingleChatType,
			req,
		)
		if err != nil {
			return nil, err
		}
	}
	if !isSend {
		prommetrics.SingleChatMsgProcessFailedCounter.Inc()
		return nil, nil
	} else {
		if err := m.webhookBeforeMsgModify(ctx, &m.config.WebhooksConfig.BeforeMsgModify, req); err != nil {
			return nil, err
		}

		if dupResp, derr := m.reserveIdempotency(ctx, msgprocessor.GetConversationIDByMsg(req.MsgData), req.MsgData); derr != nil {
			return nil, derr
		} else if dupResp != nil {
			return dupResp, nil
		}
		convID := msgprocessor.GetConversationIDByMsg(req.MsgData)
		if err := m.MsgDatabase.MsgToMQ(ctx, conversationutil.GenConversationUniqueKeyForSingle(req.MsgData.SendID, req.MsgData.RecvID), req.MsgData); err != nil {
			m.releaseIdempotency(ctx, convID, req.MsgData)
			prommetrics.SingleChatMsgProcessFailedCounter.Inc()
			return nil, err
		}
		m.webhookAfterSendSingleMsg(ctx, &m.config.WebhooksConfig.AfterSendSingleMsg, req)
		prommetrics.SingleChatMsgProcessSuccessCounter.Inc()
		return &pbmsg.SendMsgResp{
			ServerMsgID: req.MsgData.ServerMsgID,
			ClientMsgID: req.MsgData.ClientMsgID,
			SendTime:    req.MsgData.SendTime,
		}, nil
	}
}
