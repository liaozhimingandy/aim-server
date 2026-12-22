package rpc

import (
	"context"

	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/service"

	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/aim-im/aim-tools/mcontext"
)

// Client 是网关侧对独立 QR RPC 服务的调用适配器，实现 handler.InviteService。
type Client struct {
	remote pbqr.QRClient
}

func NewClient(remote pbqr.QRClient) *Client {
	return &Client{remote: remote}
}

func withOperator(ctx context.Context, userID string) context.Context {
	if userID == "" || mcontext.GetOpUserID(ctx) == userID {
		return ctx
	}
	return mcontext.WithOpUserIDContext(ctx, userID)
}

func (c *Client) CreateFriendInvite(ctx context.Context, creatorUserID string) (*service.CreateInviteResult, error) {
	resp, err := c.remote.CreateFriendInvite(withOperator(ctx, creatorUserID), &pbqr.CreateFriendInviteReq{})
	if err != nil {
		return nil, err
	}
	return createInviteResultFromPB(resp.Result), nil
}

func (c *Client) RefreshFriendInvite(ctx context.Context, creatorUserID string) (*service.CreateInviteResult, error) {
	resp, err := c.remote.RefreshFriendInvite(withOperator(ctx, creatorUserID), &pbqr.RefreshFriendInviteReq{})
	if err != nil {
		return nil, err
	}
	return createInviteResultFromPB(resp.Result), nil
}

func (c *Client) CreateGroupInvite(ctx context.Context, creatorUserID string, in service.CreateGroupInviteInput) (*service.CreateInviteResult, error) {
	resp, err := c.remote.CreateGroupInvite(withOperator(ctx, creatorUserID), &pbqr.CreateGroupInviteReq{
		GroupId:          in.GroupID,
		ExpireAt:         in.ExpireAt,
		ExpireSeconds:    in.ExpireSeconds,
		UsageLimit:       int32(in.UsageLimit),
		ApprovalRequired: in.ApprovalRequired,
	})
	if err != nil {
		return nil, err
	}
	return createInviteResultFromPB(resp.Result), nil
}

func (c *Client) ResolveInvite(ctx context.Context, rawToken string) (*service.ResolveResult, error) {
	resp, err := c.remote.ResolveInvite(ctx, &pbqr.ResolveInviteReq{Token: rawToken})
	if err != nil {
		return nil, err
	}
	return resolveResultFromPB(resp.Result), nil
}

func (c *Client) AcceptFriendInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*service.AcceptFriendInviteResult, error) {
	resp, err := c.remote.AcceptFriendInvite(withOperator(ctx, viewerUserID), &pbqr.AcceptFriendInviteReq{
		Token:  rawToken,
		ReqMsg: reqMsg,
		Ex:     ex,
	})
	if err != nil {
		return nil, err
	}
	return acceptFriendResultFromPB(resp.Result), nil
}

func (c *Client) AcceptGroupInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*service.AcceptGroupInviteResult, error) {
	resp, err := c.remote.AcceptGroupInvite(withOperator(ctx, viewerUserID), &pbqr.AcceptGroupInviteReq{
		Token:  rawToken,
		ReqMsg: reqMsg,
		Ex:     ex,
	})
	if err != nil {
		return nil, err
	}
	return acceptGroupResultFromPB(resp.Result), nil
}

func (c *Client) RevokeInvite(ctx context.Context, creatorUserID string, inviteID int64) error {
	_, err := c.remote.RevokeInvite(withOperator(ctx, creatorUserID), &pbqr.RevokeInviteReq{Id: inviteID})
	return err
}

func (c *Client) GetInviteList(ctx context.Context, creatorUserID string, in service.ListInvitesInput) (int64, []*model.InviteCode, error) {
	req := &pbqr.GetInviteListReq{Page: int32(in.Page), PageSize: int32(in.PageSize)}
	if in.InviteType != nil {
		req.InviteType = int32(*in.InviteType)
	}
	if in.Status != nil {
		req.Status = int32(*in.Status)
	}
	resp, err := c.remote.GetInviteList(withOperator(ctx, creatorUserID), req)
	if err != nil {
		return 0, nil, err
	}
	list := make([]*model.InviteCode, 0, len(resp.List))
	for _, inv := range resp.List {
		list = append(list, inviteFromPB(inv))
	}
	return resp.Total, list, nil
}
