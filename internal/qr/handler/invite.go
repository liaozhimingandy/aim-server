package handler

import (
	"context"
	"errors"
	"io"
	"strconv"

	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/service"
	"aim/aim-server/pkg/common/servererrs"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

// InviteService QR 业务契约，本地 service.Service 与远程 gRPC Client 均实现该接口。
type InviteService interface {
	CreateFriendInvite(ctx context.Context, creatorUserID string) (*service.CreateInviteResult, error)
	RefreshFriendInvite(ctx context.Context, creatorUserID string) (*service.CreateInviteResult, error)
	CreateGroupInvite(ctx context.Context, creatorUserID string, in service.CreateGroupInviteInput) (*service.CreateInviteResult, error)
	ResolveInvite(ctx context.Context, rawToken string) (*service.ResolveResult, error)
	AcceptFriendInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*service.AcceptFriendInviteResult, error)
	AcceptGroupInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*service.AcceptGroupInviteResult, error)
	RevokeInvite(ctx context.Context, creatorUserID string, inviteID int64) error
	GetInviteList(ctx context.Context, creatorUserID string, in service.ListInvitesInput) (int64, []*model.InviteCode, error)
}

// Handler QR 邀请凭证 HTTP 入口，统一挂载在 /qr 前缀下。
type Handler struct {
	svc InviteService
}

func New(svc InviteService) *Handler {
	return &Handler{svc: svc}
}

type createGroupInviteRequest struct {
	GroupID          string `json:"group_id"`
	ExpireAt         int64  `json:"expire_at"`
	ExpireSeconds    int64  `json:"expire_seconds"`
	UsageLimit       int    `json:"usage_limit"`
	ApprovalRequired bool   `json:"approval_required"`
}

type tokenRequest struct {
	Token   string `json:"token"`
	URI     string `json:"uri"`
	ReqMsg  string `json:"req_msg"`
	Message string `json:"message"`
	Ex      string `json:"ex"`
}

type revokeRequest struct {
	ID       int64 `json:"id"`
	InviteID int64 `json:"invite_id"`
}

func requestToken(req tokenRequest) string {
	if req.Token != "" {
		return req.Token
	}
	return req.URI
}

func requestMessage(req tokenRequest) string {
	if req.ReqMsg != "" {
		return req.ReqMsg
	}
	return req.Message
}

func operatorContext(c *gin.Context, userID string) context.Context {
	base := c.Request.Context()
	if opID := c.GetString(constant.OperationID); opID != "" {
		base = mcontext.SetOperationID(base, opID)
	}
	ctx := mcontext.WithOpUserIDContext(base, userID)
	if platform := c.GetString(constant.OpUserPlatform); platform != "" {
		ctx = mcontext.WithOpUserPlatformContext(ctx, platform)
	}
	return ctx
}

func currentUserID(c *gin.Context) string {
	return c.GetString(constant.OpUserID)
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

func parseTokenBody(c *gin.Context) (tokenRequest, error) {
	var req tokenRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		return req, err
	}
	if requestToken(req) == "" {
		return req, servererrs.ErrArgs.WrapMsg("token is required")
	}
	return req, nil
}

// CreateFriendInvite POST /qr/friend/create
func (h *Handler) CreateFriendInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	resp, err := h.svc.CreateFriendInvite(operatorContext(c, userID), userID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// RefreshFriendInvite POST /qr/friend/refresh
func (h *Handler) RefreshFriendInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	resp, err := h.svc.RefreshFriendInvite(operatorContext(c, userID), userID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// CreateGroupInvite POST /qr/group/create
func (h *Handler) CreateGroupInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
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
	resp, err := h.svc.CreateGroupInvite(operatorContext(c, userID), userID, service.CreateGroupInviteInput{
		GroupID:          req.GroupID,
		ExpireAt:         req.ExpireAt,
		ExpireSeconds:    req.ExpireSeconds,
		UsageLimit:       req.UsageLimit,
		ApprovalRequired: req.ApprovalRequired,
	})
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// ResolveInvite POST /qr/resolve
func (h *Handler) ResolveInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	req, err := parseTokenBody(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := h.svc.ResolveInvite(operatorContext(c, userID), requestToken(req))
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// AcceptFriendInvite POST /qr/friend/accept
func (h *Handler) AcceptFriendInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	req, err := parseTokenBody(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := h.svc.AcceptFriendInvite(operatorContext(c, userID), userID, requestToken(req), requestMessage(req), req.Ex)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// AcceptGroupInvite POST /qr/group/accept
func (h *Handler) AcceptGroupInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	req, err := parseTokenBody(c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	resp, err := h.svc.AcceptGroupInvite(operatorContext(c, userID), userID, requestToken(req), requestMessage(req), req.Ex)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, resp)
}

// RevokeInvite POST /qr/revoke
func (h *Handler) RevokeInvite(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req revokeRequest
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
	if err := h.svc.RevokeInvite(operatorContext(c, userID), userID, inviteID); err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"revoked": true})
}

type listInvitesResponse struct {
	Total int64               `json:"total"`
	List  []*model.InviteCode `json:"list"`
}

// GetInviteList GET /qr/list
func (h *Handler) GetInviteList(c *gin.Context) {
	userID := currentUserID(c)
	if userID == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var in service.ListInvitesInput
	if raw := c.Query("page"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid page"))
			return
		}
		in.Page = v
	}
	if raw := c.Query("page_size"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid page_size"))
			return
		}
		in.PageSize = v
	}
	if raw := c.Query("invite_type"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 16)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInvalidInviteType.Wrap())
			return
		}
		t := model.InviteType(v)
		in.InviteType = &t
	}
	if raw := c.Query("status"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 16)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid status"))
			return
		}
		s := model.InviteStatus(v)
		in.Status = &s
	}
	total, list, err := h.svc.GetInviteList(operatorContext(c, userID), userID, in)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if list == nil {
		list = []*model.InviteCode{}
	}
	apiresp.GinSuccess(c, listInvitesResponse{Total: total, List: list})
}
