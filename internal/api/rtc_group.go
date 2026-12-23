package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/gin-gonic/gin"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"aim/aim-server/internal/rtc"
	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/timeutil"
)

// NotifyGroupCallEvent 把群通话事件复用 IM WebSocket 的 BusinessNotification 通道下发。
// 与单人 rtc.call 通知同构，只是 detail.key 使用 "rtc.group_call"、按 eventID 去重；
// 不落会话、不计未读（IsSendMsg=false），不新建 RTC 长连接。
func (n *rtcNotifier) NotifyGroupCallEvent(ctx context.Context, recvUserID string, event rtc.GroupCallEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	detail := jsonutil.StructToJsonString(&struct {
		Key  string `json:"key"`
		Data string `json:"data"`
	}{Key: "rtc.group_call", Data: string(payload)})
	req := &msg.SendMsgReq{MsgData: &sdkws.MsgData{
		SendID:      n.adminID,
		RecvID:      recvUserID,
		Content:     []byte(jsonutil.StructToJsonString(&sdkws.NotificationElem{Detail: detail})),
		MsgFrom:     constant.SysMsgType,
		ContentType: constant.BusinessNotification,
		SessionType: constant.SingleChatType,
		CreateTime:  timeutil.GetCurrentTimestampByMill(),
		ClientMsgID: idutil.GetMsgIDByMD5(fmt.Sprintf("%s:%s", event.EventID, recvUserID)),
		Options: config.GetOptionsByNotification(config.NotificationConfig{
			IsSendMsg:        false,
			ReliabilityLevel: 1,
			UnreadCount:      false,
		}, nil),
	}}
	_, err = n.c.SendMsg(ctx, req)
	return err
}

// WriteCallRecord 把通话记录写入 IM 消息体系。GroupID 为空时是第三阶段的单聊记录；
// 非空时是第四阶段的群通话记录：SessionType=GroupChatType、GroupID 落群会话 sg_<groupID>，
// 持久化/Seq/Kafka/离线同步/会话 latestMsg 全部由现有消息链路完成。
func (w *rtcCallRecordWriter) WriteCallRecord(ctx context.Context, m *rtc.CallRecordMessage) (string, error) {
	opts := msgprocessorOptionsForCallRecord()
	md := &sdkws.MsgData{
		SendID:      m.SendID,
		RecvID:      m.RecvID,
		ClientMsgID: m.ClientMsgID,
		MsgFrom:     constant.SysMsgType,
		ContentType: m.ContentType,
		Content:     m.Content,
		CreateTime:  m.SendTime,
		SendTime:    m.SendTime,
		Status:      constant.MsgStatusSendSuccess,
		Options:     opts,
	}
	if m.GroupID != "" {
		md.SessionType = constant.ReadGroupChatType
		md.GroupID = m.GroupID
		md.RecvID = ""
	} else {
		md.SessionType = constant.SingleChatType
	}
	resp, err := w.c.SendMsg(ctx, &msg.SendMsgReq{MsgData: md})
	if err != nil {
		return "", err
	}
	return resp.ServerMsgID, nil
}

// ---- 群通话 API 请求/响应 ----

type startGroupCallReq struct {
	GroupID        string   `json:"groupID" binding:"required"`
	CallType       int16    `json:"callType" binding:"required"`
	DeviceID       string   `json:"deviceID" binding:"required"`
	InviteUserIDs  []string `json:"inviteUserIDs"`
}

type groupCallActionReq struct {
	CallID   string `json:"callID" binding:"required"`
	DeviceID string `json:"deviceID"`
	Reason   string `json:"reason"`
	UserID   string `json:"userID"`
}

type groupInviteReq struct {
	CallID  string   `json:"callID" binding:"required"`
	UserIDs []string `json:"userIDs" binding:"required"`
}

type groupCallStateReq struct {
	CallID string `json:"callID" binding:"required"`
}

type groupReportConnectionReq struct {
	CallID   string `json:"callID" binding:"required"`
	DeviceID string `json:"deviceID" binding:"required"`
	State    string `json:"state" binding:"required"`
}

// GroupCallView 是群通话主记录快照。
type GroupCallView struct {
	CallID          string `json:"callID"`
	GroupID         string `json:"groupID"`
	RoomName        string `json:"roomName"`
	CallType        int16  `json:"callType"`
	InitiatorID     string `json:"initiatorID"`
	State           int16  `json:"state"`
	MaxParticipants int    `json:"maxParticipants"`
	Participants    int    `json:"participants"`
	CreatedTime     int64  `json:"createdTime"`
	StartedTime     int64  `json:"startedTime"`
	EndTime         int64  `json:"endTime"`
	EndReason       string `json:"endReason"`
}

// GroupMemberView 是群通话成员参与状态快照。
type GroupMemberView struct {
	UserID              string `json:"userID"`
	DeviceID            string `json:"deviceID"`
	ParticipantIdentity string `json:"participantIdentity"`
	JoinState           int16  `json:"joinState"`
	JoinedAt            int64  `json:"joinedAt"`
	LeftAt              int64  `json:"leftAt"`
	UpdateTime          int64  `json:"updateTime"`
}

func toGroupCallView(c *rtc.GroupCall, occupied int) GroupCallView {
	return GroupCallView{
		CallID: c.CallID, GroupID: c.GroupID, RoomName: c.RoomName, CallType: c.CallType,
		InitiatorID: c.InitiatorID, State: int16(c.State), MaxParticipants: c.MaxParticipants,
		Participants: occupied, CreatedTime: c.CreatedTime, StartedTime: c.StartedTime,
		EndTime: c.EndTime, EndReason: c.EndReason,
	}
}

func toGroupMemberView(m *rtc.GroupMember) GroupMemberView {
	return GroupMemberView{
		UserID: m.UserID, DeviceID: m.DeviceID, ParticipantIdentity: m.ParticipantIdentity,
		JoinState: int16(m.JoinState), JoinedAt: m.JoinedAt, LeftAt: m.LeftAt, UpdateTime: m.UpdateTime,
	}
}

func toGroupMemberViews(members []*rtc.GroupMember) []GroupMemberView {
	out := make([]GroupMemberView, 0, len(members))
	for _, m := range members {
		out = append(out, toGroupMemberView(m))
	}
	return out
}

func countOccupied(members []*rtc.GroupMember) int {
	n := 0
	for _, m := range members {
		if m.JoinState.OccupiesSlot() {
			n++
		}
	}
	return n
}

// StartGroupCall 在群聊中发起群语音/视频通话。
func (a *RTCApi) StartGroupCall(c *gin.Context) {
	var req startGroupCallReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("groupID, callType and deviceID are required"))
		return
	}
	call, join, err := a.svc.StartGroupCall(c, mcontext.GetOpUserID(c), req.GroupID, req.CallType, req.DeviceID, req.InviteUserIDs)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, 1), "join": join})
}

// InviteGroupMembers 邀请指定群成员加入群通话。
func (a *RTCApi) InviteGroupMembers(c *gin.Context) {
	var req groupInviteReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID and userIDs are required"))
		return
	}
	members, err := a.svc.InviteGroupMembers(c, req.CallID, mcontext.GetOpUserID(c), req.UserIDs)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"members": toGroupMemberViews(members)})
}

// AcceptGroupCall 成员接受群通话邀请（不占名额）。
func (a *RTCApi) AcceptGroupCall(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil || req.DeviceID == "" {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID and deviceID are required"))
		return
	}
	call, member, err := a.svc.AcceptGroupCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied), "member": toGroupMemberView(member)})
}

// RejectGroupCall 成员拒绝群通话邀请（不占名额）。
func (a *RTCApi) RejectGroupCall(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	call, member, err := a.svc.RejectGroupCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID, req.Reason)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied), "member": toGroupMemberView(member)})
}

// JoinGroupCall 原子占用名额并返回 LiveKit 加入凭证。
func (a *RTCApi) JoinGroupCall(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil || req.DeviceID == "" {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID and deviceID are required"))
		return
	}
	call, join, err := a.svc.JoinGroupCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied), "join": join})
}

// LeaveGroupCall 主动离开群通话并释放名额。
func (a *RTCApi) LeaveGroupCall(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil || req.DeviceID == "" {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID and deviceID are required"))
		return
	}
	call, err := a.svc.LeaveGroupCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID, req.Reason)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied)})
}

// EndGroupCall 结束整场群通话（发起者 / 群主 / 群管理员）。
func (a *RTCApi) EndGroupCall(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	call, err := a.svc.EndGroupCall(c, req.CallID, mcontext.GetOpUserID(c), req.Reason)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, 0)})
}

// RemoveGroupCallMember 管理员移除群通话成员。
func (a *RTCApi) RemoveGroupCallMember(c *gin.Context) {
	var req groupCallActionReq
	if err := c.ShouldBindJSON(&req); err != nil || req.UserID == "" {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID and userID are required"))
		return
	}
	call, err := a.svc.RemoveGroupCallMember(c, req.CallID, mcontext.GetOpUserID(c), req.UserID, req.Reason)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied)})
}

// GetGroupCallState 返回群通话状态与全部成员参与状态（仅群成员可查）。
func (a *RTCApi) GetGroupCallState(c *gin.Context) {
	var req groupCallStateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	call, members, err := a.svc.GetGroupCallState(c, req.CallID, mcontext.GetOpUserID(c))
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, countOccupied(members)), "members": toGroupMemberViews(members)})
}

// GetGroupCallParticipants 返回群通话成员列表与加入状态。
func (a *RTCApi) GetGroupCallParticipants(c *gin.Context) {
	var req groupCallStateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	members, err := a.svc.GetGroupCallParticipants(c, req.CallID, mcontext.GetOpUserID(c))
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"members": toGroupMemberViews(members)})
}

// ListIncomingGroupCalls 返回当前用户被邀请且仍在进行的群通话。
func (a *RTCApi) ListIncomingGroupCalls(c *gin.Context) {
	calls, err := a.svc.ListIncomingGroupCalls(c, mcontext.GetOpUserID(c))
	if err != nil {
		respondRTCError(c, err)
		return
	}
	views := make([]GroupCallView, 0, len(calls))
	for _, item := range calls {
		occupied, _ := a.svc.OccupiedParticipants(c, item.CallID)
		views = append(views, toGroupCallView(item, occupied))
	}
	apiresp.GinSuccess(c, gin.H{"calls": views})
}

// ReportGroupConnection 上报媒体连接断开/重连（宽限期与状态恢复）。
func (a *RTCApi) ReportGroupConnection(c *gin.Context) {
	var req groupReportConnectionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID, deviceID and state are required"))
		return
	}
	call, member, err := a.svc.ReportGroupConnection(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID, req.State)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	occupied, _ := a.svc.OccupiedParticipants(c, call.CallID)
	apiresp.GinSuccess(c, gin.H{"call": toGroupCallView(call, occupied), "member": toGroupMemberView(member)})
}