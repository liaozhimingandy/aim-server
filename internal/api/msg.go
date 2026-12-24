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

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"

	"aim/aim-server/pkg/apistruct"
	"aim/aim-server/pkg/authverify"
	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/rpcli"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/a2r"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/utils/datautil"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/timeutil"
	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
)

type MessageApi struct {
	Client             msg.MsgClient
	userClient         *rpcli.UserClient
	conversationClient *rpcli.ConversationClient
	imAdminUserID      []string
	validate           *validator.Validate
}

func NewMessageApi(client msg.MsgClient, userClient *rpcli.UserClient, conversationClient *rpcli.ConversationClient, imAdminUserID []string) MessageApi {
	return MessageApi{Client: client, userClient: userClient, conversationClient: conversationClient, imAdminUserID: imAdminUserID, validate: validator.New()}
}

func (*MessageApi) SetOptions(options map[string]bool, value bool) {
	datautil.SetSwitchFromOptions(options, constant.IsHistory, value)
	datautil.SetSwitchFromOptions(options, constant.IsPersistent, value)
	datautil.SetSwitchFromOptions(options, constant.IsSenderSync, value)
	datautil.SetSwitchFromOptions(options, constant.IsConversationUpdate, value)
}

func (m *MessageApi) newUserSendMsgReq(_ *gin.Context, params *apistruct.SendMsg) *msg.SendMsgReq {
	var newContent string
	options := make(map[string]bool, 5)
	switch params.ContentType {
	case constant.OANotification:
		notification := sdkws.NotificationElem{}
		notification.Detail = jsonutil.StructToJsonString(params.Content)
		newContent = jsonutil.StructToJsonString(&notification)
	case constant.Text:
		// 文本消息的 content 就是正文本身，不能再包一层 JSON。
		// 否则同一条文本经 HTTP API 写入是 {"content":"..."}，经网关写入是原文，
		// 存储层出现两种形状，各端只能各自猜测。
		newContent = textElemContent(params.Content)
	default:
		// 其余类型一律序列化成 JSON 对象落库，与网关链路形状保持一致。
		newContent = jsonutil.StructToJsonString(params.Content)
	}
	if params.IsOnlineOnly {
		m.SetOptions(options, false)
	}
	if params.NotOfflinePush {
		datautil.SetSwitchFromOptions(options, constant.IsOfflinePush, false)
	}
	clientMsgID := params.ClientMsgID
	if clientMsgID == "" {
		clientMsgID = idutil.GetMsgIDByMD5(params.SendID)
	}
	pbData := msg.SendMsgReq{
		MsgData: &sdkws.MsgData{
			SendID:           params.SendID,
			GroupID:          params.GroupID,
			ClientMsgID:      clientMsgID,
			SenderPlatformID: params.SenderPlatformID,
			SenderNickname:   params.SenderNickname,
			SenderFaceURL:    params.SenderFaceURL,
			SessionType:      params.SessionType,
			MsgFrom:          constant.UserMsgType,
			ContentType:      params.ContentType,
			Content:          []byte(newContent),
			CreateTime:       timeutil.GetCurrentTimestampByMill(),
			SendTime:         params.SendTime,
			Options:          options,
			OfflinePushInfo:  params.OfflinePushInfo,
			Ex:               params.Ex,
		},
	}
	return &pbData
}

func (m *MessageApi) GetSeq(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetMaxSeq, m.Client)
}

// textElemContent 取出文本消息的正文。
// 兼容三种入参形态：裸字符串 "hi"、{"content":"hi"}（标准 TextElem）、{"text":"hi"}。
func textElemContent(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case map[string]any:
		for _, key := range []string{"content", "text"} {
			if s, ok := v[key].(string); ok {
				return s
			}
		}
	}
	return ""
}

func (m *MessageApi) PullMsgBySeqs(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.PullMessageBySeqs, m.Client)
}

func (m *MessageApi) RevokeMsg(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.RevokeMsg, m.Client)
}

func (m *MessageApi) MarkMsgsAsRead(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.MarkMsgsAsRead, m.Client)
}

func (m *MessageApi) MarkConversationAsRead(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.MarkConversationAsRead, m.Client)
}

func (m *MessageApi) GetConversationsHasReadAndMaxSeq(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetConversationsHasReadAndMaxSeq, m.Client)
}

func (m *MessageApi) SetConversationHasReadSeq(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.SetConversationHasReadSeq, m.Client)
}

func (m *MessageApi) ClearConversationsMsg(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.ClearConversationsMsg, m.Client)
}

func (m *MessageApi) UserClearAllMsg(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.UserClearAllMsg, m.Client)
}

func (m *MessageApi) DeleteMsgs(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.DeleteMsgs, m.Client)
}

func (m *MessageApi) DeleteMsgPhysicalBySeq(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.DeleteMsgPhysicalBySeq, m.Client)
}

func (m *MessageApi) DeleteMsgPhysical(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.DeleteMsgPhysical, m.Client)
}

// getSendMsgReq 把 HTTP 入参转换成内部写入请求。
//
// 这里刻意不再按 contentType 做结构体强校验：网关链路写库的是客户端原始 payload，
// HTTP 链路如果再用 apistruct 结构体（字段名、嵌套层级、required 都很严）过一遍，
// 同一条消息就会因为"入口不同"被接受或被拒。内容合法性统一交给 msgcontent.Validate，
// 两条链路共用一套规则；类型是否受支持也由它裁决，而不是靠这里的 switch 白名单。
func (m *MessageApi) getSendMsgReq(c *gin.Context, req apistruct.SendMsg) (*msg.SendMsgReq, error) {
	log.ZDebug(c, "getSendMsgReq", "contentType", req.ContentType, "content", req.Content)
	if req.ContentType == constant.OANotification {
		req.SessionType = constant.NotificationChatType
		if err := m.userClient.GetNotificationByID(c, req.SendID); err != nil {
			return nil, err
		}
	}
	sendMsgReq := m.newUserSendMsgReq(c, &req)
	if err := msgcontent.Validate(sendMsgReq.MsgData.ContentType, sendMsgReq.MsgData.Content); err != nil {
		return nil, errs.ErrArgs.WrapMsg(err.Error())
	}
	return sendMsgReq, nil
}

// SendMessage handles the sending of a message. It's an HTTP handler function to be used with Gin framework.
func (m *MessageApi) SendMessage(c *gin.Context) {
	// Initialize a request struct for sending a message.
	req := apistruct.SendMsgReq{}

	// Bind the JSON request body to the request struct.
	if err := c.BindJSON(&req); err != nil {
		// Respond with an error if request body binding fails.
		apiresp.GinError(c, errs.ErrArgs.WithDetail(err.Error()).Wrap())
		return
	}

	// Check if the user has the app manager role.
	if !authverify.IsAppManagerUid(c, m.imAdminUserID) {
		// Respond with a permission error if the user is not an app manager.
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("only app manager can send message"))
		return
	}

	// Prepare the message request with additional required data.
	sendMsgReq, err := m.getSendMsgReq(c, req.SendMsg)
	if err != nil {
		// Log and respond with an error if preparation fails.
		apiresp.GinError(c, err)
		return
	}

	// Set the receiver ID in the message data.
	sendMsgReq.MsgData.RecvID = req.RecvID

	// Attempt to send the message using the client.
	respPb, err := m.Client.SendMsg(c, sendMsgReq)
	if err != nil {
		// Set the status to failed and respond with an error if sending fails.
		apiresp.GinError(c, err)
		return
	}

	// Set the status to successful if the message is sent.
	var status = constant.MsgSendSuccessed

	// Attempt to update the message sending status in the system.
	_, err = m.Client.SetSendMsgStatus(c, &msg.SetSendMsgStatusReq{
		Status: int32(status),
	})

	if err != nil {
		// Log the error if updating the status fails.
		apiresp.GinError(c, err)
		return
	}

	// Respond with a success message and the response payload.
	apiresp.GinSuccess(c, respPb)
}

func (m *MessageApi) SendBusinessNotification(c *gin.Context) {
	req := struct {
		Key        string `json:"key"`
		Data       string `json:"data"`
		SendUserID string `json:"sendUserID" binding:"required"`
		RecvUserID string `json:"recvUserID" binding:"required"`
	}{}
	if err := c.BindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WithDetail(err.Error()).Wrap())
		return
	}

	if !authverify.IsAppManagerUid(c, m.imAdminUserID) {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("only app manager can send message"))
		return
	}
	sendMsgReq := msg.SendMsgReq{
		MsgData: &sdkws.MsgData{
			SendID: req.SendUserID,
			RecvID: req.RecvUserID,
			Content: []byte(jsonutil.StructToJsonString(&sdkws.NotificationElem{
				Detail: jsonutil.StructToJsonString(&struct {
					Key  string `json:"key"`
					Data string `json:"data"`
				}{Key: req.Key, Data: req.Data}),
			})),
			MsgFrom:     constant.SysMsgType,
			ContentType: constant.BusinessNotification,
			SessionType: constant.SingleChatType,
			CreateTime:  timeutil.GetCurrentTimestampByMill(),
			ClientMsgID: idutil.GetMsgIDByMD5(mcontext.GetOpUserID(c)),
			Options: config.GetOptionsByNotification(config.NotificationConfig{
				IsSendMsg:        false,
				ReliabilityLevel: 1,
				UnreadCount:      false,
			}, nil),
		},
	}
	respPb, err := m.Client.SendMsg(c, &sendMsgReq)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, respPb)
}

func (m *MessageApi) BatchSendMsg(c *gin.Context) {
	var (
		req  apistruct.BatchSendMsgReq
		resp apistruct.BatchSendMsgResp
	)
	if err := c.BindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WithDetail(err.Error()).Wrap())
		return
	}
	if err := authverify.CheckAdmin(c, m.imAdminUserID); err != nil {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("only app manager can send message"))
		return
	}

	var recvIDs []string
	if req.IsSendAll {
		var pageNumber int32 = 1
		const showNumber = 500
		for {
			recvIDsPart, err := m.userClient.GetAllUserIDs(c, pageNumber, showNumber)
			if err != nil {
				apiresp.GinError(c, err)
				return
			}
			recvIDs = append(recvIDs, recvIDsPart...)
			if len(recvIDsPart) < showNumber {
				break
			}
			pageNumber++
		}
	} else {
		recvIDs = req.RecvIDs
	}
	log.ZDebug(c, "BatchSendMsg nums", "nums ", len(recvIDs))
	sendMsgReq, err := m.getSendMsgReq(c, req.SendMsg)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	for _, recvID := range recvIDs {
		sendMsgReq.MsgData.RecvID = recvID
		rpcResp, err := m.Client.SendMsg(c, sendMsgReq)
		if err != nil {
			resp.FailedIDs = append(resp.FailedIDs, recvID)
			continue
		}
		resp.Results = append(resp.Results, &apistruct.SingleReturnResult{
			ServerMsgID: rpcResp.ServerMsgID,
			ClientMsgID: rpcResp.ClientMsgID,
			SendTime:    rpcResp.SendTime,
			RecvID:      recvID,
		})
	}
	apiresp.GinSuccess(c, resp)
}

func (m *MessageApi) CheckMsgIsSendSuccess(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetSendMsgStatus, m.Client)
}

func (m *MessageApi) GetUsersOnlineStatus(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetSendMsgStatus, m.Client)
}

func (m *MessageApi) GetActiveUser(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetActiveUser, m.Client)
}

func (m *MessageApi) GetActiveGroup(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetActiveGroup, m.Client)
}

func (m *MessageApi) SearchMsg(c *gin.Context) {
	// SearchMessageReq 没有 conversationID 字段，而客户端只会传 conversationID。
	// 这里先把 conversationID 解析成存储层可用的条件，否则条件全空会退化成全表扫描。
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		apiresp.GinError(c, errs.WrapMsg(err, "read request body failed"))
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	var extra struct {
		ConversationID string `json:"conversationID"`
	}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &extra)
	}
	callerID := mcontext.GetOpUserID(c)
	a2r.Call(c, msg.MsgClient.SearchMessage, m.Client, &a2r.Option[msg.SearchMessageReq, msg.SearchMessageResp]{
		BindAfter: func(req *msg.SearchMessageReq) error {
			return m.fillSearchConversation(c, req, extra.ConversationID, callerID)
		},
	})
}

// fillSearchConversation 把会话 ID 翻译成 SearchMessageReq 能表达的条件。
//
// 群聊 sg_<groupID>：存储层按 group_id 过滤，调用方必须是该群成员
// （用会话记录判定，群成员的会话由系统消息创建）。
// 单聊 si_<a>_<b>：存储层用 send_id/recv_id 推导 conversation_id，必须还原出双方。
// 用户 ID 本身可能含下划线（probe_d），不能简单 Split("_")；这里利用"会话 ID 由双方
// 排序后拼接"的规则，从调用方自己那一侧切分，再回推会话 ID 校验，切错必然对不上，
// 因此不会读到别人的会话。
func (m *MessageApi) fillSearchConversation(ctx context.Context, req *msg.SearchMessageReq, conversationID, callerID string) error {
	if conversationID == "" {
		return nil
	}
	if gid, ok := strings.CutPrefix(conversationID, "sg_"); ok {
		if gid == "" {
			return errs.ErrArgs.WrapMsg("invalid group conversationID")
		}
		if err := m.checkConversationMember(ctx, callerID, conversationID); err != nil {
			return err
		}
		req.SessionType = constant.ReadGroupChatType
		req.RecvID = gid
		return nil
	}
	if rest, ok := strings.CutPrefix(conversationID, "si_"); ok {
		if callerID == "" {
			return errs.ErrArgs.WrapMsg("caller is required for single chat search")
		}
		other, ok := splitSingleConversation(rest, callerID)
		if !ok {
			return errs.ErrNoPermission.WrapMsg("caller is not a participant of the conversation")
		}
		sendID, recvID := callerID, other
		if sendID > recvID {
			sendID, recvID = recvID, sendID
		}
		if "si_"+sendID+"_"+recvID != conversationID {
			return errs.ErrNoPermission.WrapMsg("caller is not a participant of the conversation")
		}
		req.SessionType = constant.SingleChatType
		req.SendID = sendID
		req.RecvID = recvID
		return nil
	}
	return errs.ErrArgs.WrapMsg("unknown conversationID prefix")
}

// splitSingleConversation 从 si_ 之后的片段里切出对方用户 ID。
func splitSingleConversation(rest, callerID string) (string, bool) {
	if other, ok := strings.CutPrefix(rest, callerID+"_"); ok && other != "" {
		return other, true
	}
	if other, ok := strings.CutSuffix(rest, "_"+callerID); ok && other != "" {
		return other, true
	}
	return "", false
}

// checkConversationMember 用会话记录判断调用方是否属于该会话，避免任意用户按 groupID 拉群消息。
func (m *MessageApi) checkConversationMember(ctx context.Context, callerID, conversationID string) error {
	if m.conversationClient == nil {
		return nil
	}
	if callerID == "" {
		return errs.ErrArgs.WrapMsg("caller is required")
	}
	conv, err := m.conversationClient.GetConversation(ctx, conversationID, callerID)
	if err != nil || conv == nil || conv.ConversationID == "" {
		return errs.ErrNoPermission.WrapMsg("caller is not a member of the conversation")
	}
	return nil
}

func (m *MessageApi) GetServerTime(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetServerTime, m.Client)
}

func (m *MessageApi) GetStreamMsg(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetServerTime, m.Client)
}

func (m *MessageApi) AppendStreamMsg(c *gin.Context) {
	a2r.Call(c, msg.MsgClient.GetServerTime, m.Client)
}
