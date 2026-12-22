package api

import (
	"errors"
	"io"
	"strconv"

	"aim/aim-server/pkg/common/servererrs"

	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

// QRApi QR 邀请凭证 HTTP 入口，通过 gRPC 调用独立 aim-rpc-qr 服务。
// 与 user/group 等基础 API 保持一致：HTTP 层只做参数绑定与协议转换，不直接访问数据库。
type QRApi struct {
	client pbqr.QRClient
}

func NewQRApi(client pbqr.QRClient) *QRApi {
	return &QRApi{client: client}
}

type createGroupInviteRequest struct {
	GroupID          string `json:"group_id"`
	ExpireAt         int64  `json:"expire_at"`
	ExpireSeconds    int64  `json:"expire_seconds"`
	UsageLimit       int    `json:"usage_limit"`
	ApprovalRequired bool   `json:"approval_required"`
}

type qrTokenRequest struct {
	Token   string `json:"token"`
	URI     string `json:"uri"`
	ReqMsg  string `json:"req_msg"`
	Message string `json:"message"`
	Ex      string `json:"ex"`
}

type revokeInviteRequest struct {
	ID       int64 `json:"id"`
	InviteID int64 `json:"invite_id"`
}

func (r qrTokenRequest) token() string {
	if r.Token != "" {
		return r.Token
	}
	return r.URI
}

func (r qrTokenRequest) message() string {
	if r.ReqMsg != "" {
		return r.ReqMsg
	}
	return r.Message
}

func requireQRUserID(c *gin.Context) (string, bool) {
	userID := mcontext.GetOpUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return "", false
	}
	return userID, true
}

func bindOptionalJSON(c *gin.Context, dst any) error {
	if c.Request == nil || c.Request.Body == nil {
		return nil
	}
	if err := c.ShouldBindJSON(dst); err != nil && !errors.Is(err, io.EOF) {
		return servererrs.ErrArgs.WrapMsg(err.Error())
	}
	return nil
}

func parseTokenRequest(c *gin.Context) (qrTokenRequest, error) {
	var req qrTokenRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		return req, err
	}
	if req.token() == "" {
		return req, servererrs.ErrArgs.WrapMsg("token is required")
	}
	return req, nil
}

// CreateFriendInvite POST /qr/friend/create
func (a *QRApi) CreateFriendInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	resp, err := a.client.CreateFriendInvite(c, &pbqr.CreateFriendInviteReq{})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// RefreshFriendInvite POST /qr/friend/refresh
func (a *QRApi) RefreshFriendInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	resp, err := a.client.RefreshFriendInvite(c, &pbqr.RefreshFriendInviteReq{})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// CreateGroupInvite POST /qr/group/create
func (a *QRApi) CreateGroupInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	var req createGroupInviteRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	if req.GroupID == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("group_id is required"))
		return
	}
	resp, err := a.client.CreateGroupInvite(c, &pbqr.CreateGroupInviteReq{
		GroupId:          req.GroupID,
		ExpireAt:         req.ExpireAt,
		ExpireSeconds:    req.ExpireSeconds,
		UsageLimit:       int32(req.UsageLimit),
		ApprovalRequired: req.ApprovalRequired,
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// ResolveInvite POST /qr/resolve
func (a *QRApi) ResolveInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	req, err := parseTokenRequest(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := a.client.ResolveInvite(c, &pbqr.ResolveInviteReq{Token: req.token()})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// AcceptFriendInvite POST /qr/friend/accept
func (a *QRApi) AcceptFriendInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	req, err := parseTokenRequest(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := a.client.AcceptFriendInvite(c, &pbqr.AcceptFriendInviteReq{
		Token:  req.token(),
		ReqMsg: req.message(),
		Ex:     req.Ex,
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// AcceptGroupInvite POST /qr/group/accept
func (a *QRApi) AcceptGroupInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	req, err := parseTokenRequest(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := a.client.AcceptGroupInvite(c, &pbqr.AcceptGroupInviteReq{
		Token:  req.token(),
		ReqMsg: req.message(),
		Ex:     req.Ex,
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp.Result)
}

// RevokeInvite POST /qr/revoke
func (a *QRApi) RevokeInvite(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	var req revokeInviteRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	inviteID := req.ID
	if inviteID == 0 {
		inviteID = req.InviteID
	}
	if inviteID <= 0 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("id is required"))
		return
	}
	if _, err := a.client.RevokeInvite(c, &pbqr.RevokeInviteReq{Id: inviteID}); err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"revoked": true})
}

type inviteListResponse struct {
	Total int64              `json:"total"`
	List  []*pbqr.InviteCode `json:"list"`
}

// GetInviteList GET /qr/list
func (a *QRApi) GetInviteList(c *gin.Context) {
	if _, ok := requireQRUserID(c); !ok {
		return
	}
	req := &pbqr.GetInviteListReq{}
	if raw := c.Query("page"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid page"))
			return
		}
		req.Page = int32(v)
	}
	if raw := c.Query("page_size"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid page_size"))
			return
		}
		req.PageSize = int32(v)
	}
	if raw := c.Query("invite_type"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInvalidInviteType.Wrap())
			return
		}
		req.InviteType = int32(v)
	}
	if raw := c.Query("status"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid status"))
			return
		}
		req.Status = int32(v)
	}
	resp, err := a.client.GetInviteList(c, req)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	list := resp.List
	if list == nil {
		list = []*pbqr.InviteCode{}
	}
	apiresp.GinSuccess(c, inviteListResponse{Total: resp.Total, List: list})
}
