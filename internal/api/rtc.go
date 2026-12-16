package api

import (
	"errors"

	"github.com/gin-gonic/gin"

	"aim/aim-server/internal/rtc"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/mcontext"
)

// RTC 业务错误码：与 SDK 侧 rtc 包的错误映射保持一致。
const (
	rtcErrCallNotFound   = 1601
	rtcErrStateConflict  = 1602
	rtcErrNoPermission   = 1603
	rtcErrCallBusy       = 1604
	rtcErrCallTerminated = 1605
	rtcErrDisabled       = 1606
	rtcErrArgs           = 1607
)

// RTCApi 暴露 AIM 通话业务接口。所有身份取自 token，客户端不能伪造 userID。
type RTCApi struct {
	svc *rtc.Service
}

func NewRTCApi(svc *rtc.Service) *RTCApi {
	return &RTCApi{svc: svc}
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
		apiresp.GinError(c, errs.New("calleeID and callType are required", rtcErrArgs))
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
		apiresp.GinError(c, errs.New("callID is required", rtcErrArgs))
		return
	}
	call, err := a.svc.AcceptCall(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
	if err != nil {
		respondRTCError(c, err)
		return
	}
	token, err := a.svc.IssueToken(c, req.CallID, mcontext.GetOpUserID(c), req.DeviceID)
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
		apiresp.GinError(c, errs.New("callID is required", rtcErrArgs))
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
		apiresp.GinError(c, errs.New("callID is required", rtcErrArgs))
		return
	}
	call, err := a.svc.GetCall(c, req.CallID)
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
		apiresp.GinError(c, errs.New("callID is required", rtcErrArgs))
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
		apiresp.GinError(c, errs.New("call not found", rtcErrCallNotFound))
	case errors.Is(err, rtc.ErrNotParticipant), errors.Is(err, rtc.ErrNoPermission):
		apiresp.GinError(c, errs.New("no permission for this call", rtcErrNoPermission))
	case errors.Is(err, rtc.ErrStateConflict):
		apiresp.GinError(c, errs.New("call state conflict", rtcErrStateConflict))
	case errors.Is(err, rtc.ErrCallBusy):
		apiresp.GinError(c, errs.New("participant already has an active call", rtcErrCallBusy))
	case errors.Is(err, rtc.ErrCallTerminated):
		apiresp.GinError(c, errs.New("call already terminated", rtcErrCallTerminated))
	case errors.Is(err, rtc.ErrRTCDisabled):
		apiresp.GinError(c, errs.New("rtc disabled or livekit not configured", rtcErrDisabled))
	default:
		apiresp.GinError(c, err)
	}
}
