package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gin-gonic/gin"

	"aim/aim-server/internal/rtc"
	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/msgprocessor"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/relation"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/timeutil"
)

// RTC 业务错误码定义在 servererrs（1801-1807）。1601-1604 属于长连接网关，
// 直接复用会让 errs 查不到码值，全部退化成 500 ServerInternalError。

// RTCApi 暴露 AIM 通话业务接口。所有身份取自 token，客户端不能伪造 userID。
type RTCApi struct {
	svc *rtc.Service
}

func NewRTCApi(svc *rtc.Service) *RTCApi {
	return &RTCApi{svc: svc}
}

// rtcRelationChecker 把 relation.FriendClient 适配成 rtc.RelationChecker。
// RTC 只读现有好友/黑名单，不维护第二份关系数据。
type rtcRelationChecker struct {
	c relation.FriendClient
}

func NewRTCRelationChecker(c relation.FriendClient) *rtcRelationChecker {
	return &rtcRelationChecker{c: c}
}

func (r *rtcRelationChecker) IsFriend(ctx context.Context, userID, targetID string) (bool, bool, error) {
	resp, err := r.c.IsFriend(ctx, &relation.IsFriendReq{UserID1: userID, UserID2: targetID})
	if err != nil {
		return false, false, err
	}
	return resp.InUser1Friends, resp.InUser2Friends, nil
}

func (r *rtcRelationChecker) IsBlack(ctx context.Context, userID, targetID string) (bool, bool, error) {
	resp, err := r.c.IsBlack(ctx, &relation.IsBlackReq{UserID1: userID, UserID2: targetID})
	if err != nil {
		return false, false, err
	}
	return resp.InUser1Blacks, resp.InUser2Blacks, nil
}

// rtcNotifier 把 RTC 事件复用 IM 的 BusinessNotification 通道下发。
// 不落会话、不计未读（IsSendMsg=false），客户端按 eventID 去重。
type rtcNotifier struct {
	c       msg.MsgClient
	adminID string
}

func NewRTCNotifier(c msg.MsgClient, adminID string) *rtcNotifier {
	return &rtcNotifier{c: c, adminID: adminID}
}

func (n *rtcNotifier) NotifyCallEvent(ctx context.Context, recvUserID string, event rtc.CallEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	detail := jsonutil.StructToJsonString(&struct {
		Key  string `json:"key"`
		Data string `json:"data"`
	}{Key: "rtc.call", Data: string(payload)})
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

// rtcCallRecordWriter 把通话记录写成一条正式 IM 单聊消息。
//
// 它只做"业务载荷 → 消息服务的 SendMsg"的转换，不自己写库、不分配 Seq、
// 不推送：持久化、Seq 分配、Kafka 投递、在线推送、离线同步、会话更新
// 全部由现有消息链路完成。
type rtcCallRecordWriter struct {
	c msg.MsgClient
}

func NewRTCCallRecordWriter(c msg.MsgClient) *rtcCallRecordWriter {
	return &rtcCallRecordWriter{c: c}
}

// msgprocessorOptionsForCallRecord 是通话记录消息（单聊/群聊共用）的消息选项：
// 进入正式会话而不是通知会话，落库、可离线拉取、更新会话 latestMsg、计未读并推送。
func msgprocessorOptionsForCallRecord() map[string]bool {
	opts := msgprocessor.NewOptions()
	opts = msgprocessor.WithOptions(opts,
		msgprocessor.WithNotNotification(true), // 进入正式会话（si_ 或 sg_），而不是通知会话
		msgprocessor.WithSendMsg(true),
		msgprocessor.WithHistory(true), // 落库，可离线拉取与查历史
		msgprocessor.WithPersistent(),
		msgprocessor.WithConversationUpdate(),
		msgprocessor.WithUnreadCount(true),
		msgprocessor.WithOfflinePush(true),
		msgprocessor.WithSenderSync(),
		// 通话记录由服务端代发，发起者没有本地“发送成功”回调，
		// 需要显式让发起端也更新会话 latestMsg/未读，否则会话列表不刷新。
		msgprocessor.WithSenderConversationUpdate(),
	)
	return opts
}

type startCallReq struct {
	CalleeID string `json:"calleeID" binding:"required"`
	CallType int16  `json:"callType" binding:"required"`
	DeviceID string `json:"deviceID"`
}

type callActionReq struct {
	CallID   string `json:"callID" binding:"required"`
	DeviceID string `json:"deviceID"`
	Reason   string `json:"reason"`
}

type callStateReq struct {
	CallID string `json:"callID" binding:"required"`
}

// CallView 是返回给客户端的通话快照。
type CallView struct {
	CallID       string `json:"callID"`
	RoomName     string `json:"roomName"`
	CallType     int16  `json:"callType"`
	CallerID     string `json:"callerID"`
	CalleeID     string `json:"calleeID"`
	CallerDevice string `json:"callerDevice"`
	CalleeDevice string `json:"calleeDevice"`
	State        int16  `json:"state"`
	EndReason    string `json:"endReason"`
	CreateTime   int64  `json:"createTime"`
	UpdateTime   int64  `json:"updateTime"`
	AnsweredTime int64  `json:"answeredTime"`
	EndTime      int64  `json:"endTime"`
}

func toView(c *rtc.Call) CallView {
	return CallView{
		CallID: c.CallID, RoomName: c.RoomName, CallType: c.CallType,
		CallerID: c.CallerID, CalleeID: c.CalleeID,
		CallerDevice: c.CallerDevice, CalleeDevice: c.CalleeDevice,
		State: int16(c.State), EndReason: c.EndReason,
		CreateTime: c.CreateTime, UpdateTime: c.UpdateTime,
		AnsweredTime: c.AnsweredTime, EndTime: c.EndTime,
	}
}

func (a *RTCApi) StartCall(c *gin.Context) {
	var req startCallReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("calleeID and callType are required"))
		return
	}
	call, err := a.svc.StartCall(c, mcontext.GetOpUserID(c), req.CalleeID, req.CallType, req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	view := toView(call)
	apiresp.GinSuccess(c, gin.H{"call": view})
}

func (a *RTCApi) AcceptCall(c *gin.Context) {
	var req callActionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	call, token, err := a.svc.AcceptCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toView(call), "join": token})
}

func (a *RTCApi) RejectCall(c *gin.Context) {
	a.simpleAction(c, func(callID, userID string, req callActionReq) (*rtc.Call, error) {
		return a.svc.RejectCall(c, callID, userID, req.Reason)
	})
}

func (a *RTCApi) CancelCall(c *gin.Context) {
	a.simpleAction(c, func(callID, userID string, req callActionReq) (*rtc.Call, error) {
		return a.svc.CancelCall(c, callID, userID)
	})
}

func (a *RTCApi) EndCall(c *gin.Context) {
	a.simpleAction(c, func(callID, userID string, req callActionReq) (*rtc.Call, error) {
		return a.svc.EndCall(c, callID, userID, req.Reason)
	})
}

func (a *RTCApi) simpleAction(c *gin.Context, fn func(callID, userID string, req callActionReq) (*rtc.Call, error)) {
	var req callActionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	call, err := fn(req.CallID, mcontext.GetOpUserID(c), req)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toView(call)})
}

func (a *RTCApi) GetCallState(c *gin.Context) {
	var req callStateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	// 只允许主叫/被叫查询，避免知道 call_id 的第三方读取他人通话。
	call, err := a.svc.GetCallForUser(c, req.CallID, mcontext.GetOpUserID(c))
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"call": toView(call)})
}

func (a *RTCApi) ListIncoming(c *gin.Context) {
	calls, err := a.svc.ListIncoming(c, mcontext.GetOpUserID(c))
	if err != nil {
		respondRTCError(c, err)
		return
	}
	views := make([]CallView, 0, len(calls))
	for _, item := range calls {
		views = append(views, toView(item))
	}
	apiresp.GinSuccess(c, gin.H{"calls": views})
}

func (a *RTCApi) GetToken(c *gin.Context) {
	var req callActionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("callID is required"))
		return
	}
	token, err := a.svc.IssueToken(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	apiresp.GinSuccess(c, token)
}

func respondRTCError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, rtc.ErrCallNotFound):
		apiresp.GinError(c, servererrs.ErrRTCCallNotFound.WrapMsg("call not found"))
	case errors.Is(err, rtc.ErrNotParticipant), errors.Is(err, rtc.ErrNoPermission):
		apiresp.GinError(c, servererrs.ErrRTCNoPermission.WrapMsg("no permission for this call"))
	case errors.Is(err, rtc.ErrStateConflict):
		apiresp.GinError(c, servererrs.ErrRTCStateConflict.WrapMsg("call state conflict"))
	case errors.Is(err, rtc.ErrCallBusy):
		apiresp.GinError(c, servererrs.ErrRTCCallBusy.WrapMsg("participant already has an active call"))
	case errors.Is(err, rtc.ErrCallTerminated):
		apiresp.GinError(c, servererrs.ErrRTCCallTerminated.WrapMsg("call already terminated"))
	case errors.Is(err, rtc.ErrRTCDisabled):
		apiresp.GinError(c, servererrs.ErrRTCDisabled.WrapMsg("rtc disabled or livekit not configured"))
	case errors.Is(err, rtc.ErrRTCBadURL):
		// 服务端配置错误（RTC_LIVEKITURL 不是 ws/wss），把真实原因带回客户端，避免只表现为“连接超时”。
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
	case errors.Is(err, rtc.ErrInvalidArgs):
		apiresp.GinError(c, servererrs.ErrRTCInvalidArgs.WrapMsg("invalid call arguments"))
	case errors.Is(err, rtc.ErrDeviceUnauthorized):
		apiresp.GinError(c, servererrs.ErrRTCDeviceUnauthorized.WrapMsg("device is not authorized for this call"))
	case errors.Is(err, rtc.ErrCallForbidden):
		apiresp.GinError(c, servererrs.ErrRTCNoPermission.WrapMsg("call forbidden by friend/blacklist policy"))
	case errors.Is(err, rtc.ErrGroupCallNotFound):
		apiresp.GinError(c, servererrs.ErrRTCGroupCallNotFound.WrapMsg("group call not found"))
	case errors.Is(err, rtc.ErrGroupCallFull):
		apiresp.GinError(c, servererrs.ErrRTCGroupCallFull.WrapMsg("group call is full"))
	case errors.Is(err, rtc.ErrGroupCallActive):
		apiresp.GinError(c, servererrs.ErrRTCGroupCallActive.WrapMsg("group already has an active group call"))
	case errors.Is(err, rtc.ErrNotGroupMember):
		apiresp.GinError(c, servererrs.ErrRTCNotGroupMember.WrapMsg("not a member of the group"))
	case errors.Is(err, rtc.ErrGroupCallForbidden):
		apiresp.GinError(c, servererrs.ErrRTCGroupCallForbidden.WrapMsg("group call action forbidden"))
	default:
		apiresp.GinError(c, err)
	}
}
