package service

import (
	"context"
	"encoding/json"
	"errors"

	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/rpcli"

	"github.com/aim-im/aim-protocol/constant"
	pbgroup "github.com/aim-im/aim-protocol/group"
	"github.com/aim-im/aim-protocol/relation"
)

// GroupBanChecker 群封禁查询接口，由 PostgreSQL 仓储实现。
type GroupBanChecker interface {
	IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error)
}

// GRPCFriendService 通过既有好友/用户 gRPC 服务实现 FriendService，不重复实现业务。
type GRPCFriendService struct {
	client relation.FriendClient
	users  *rpcli.UserClient
}

func NewGRPCFriendService(client relation.FriendClient, users *rpcli.UserClient) *GRPCFriendService {
	return &GRPCFriendService{client: client, users: users}
}

func (g *GRPCFriendService) GetUserPublicInfo(ctx context.Context, userID string) (*UserProfile, error) {
	info, err := g.users.GetUserInfo(ctx, userID)
	if err != nil {
		if errors.Is(err, servererrs.ErrRecordNotFound) || errors.Is(err, servererrs.ErrUserIDNotFound) {
			return nil, servererrs.ErrInviteTargetNotFound.Wrap()
		}
		return nil, err
	}
	if info == nil || info.UserID == "" {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	return &UserProfile{UserID: info.UserID, Nickname: info.Nickname, FaceURL: info.FaceURL}, nil
}

func (g *GRPCFriendService) IsFriend(ctx context.Context, userID1, userID2 string) (bool, error) {
	resp, err := g.client.IsFriend(ctx, &relation.IsFriendReq{UserID1: userID1, UserID2: userID2})
	if err != nil {
		return false, err
	}
	return resp.InUser1Friends || resp.InUser2Friends, nil
}

func (g *GRPCFriendService) IsBlack(ctx context.Context, userID1, userID2 string) (bool, error) {
	resp, err := g.client.IsBlack(ctx, &relation.IsBlackReq{UserID1: userID1, UserID2: userID2})
	if err != nil {
		return false, err
	}
	return resp.InUser1Blacks || resp.InUser2Blacks, nil
}

func (g *GRPCFriendService) HasPendingFriendRequest(ctx context.Context, userID1, userID2 string) (bool, error) {
	resp, err := g.client.GetDesignatedFriendsApply(ctx, &relation.GetDesignatedFriendsApplyReq{
		FromUserID: userID1,
		ToUserID:   userID2,
	})
	if err != nil {
		return false, err
	}
	for _, req := range resp.FriendRequests {
		if req.HandleResult == 0 {
			return true, nil
		}
	}
	return false, nil
}

func (g *GRPCFriendService) ApplyToAddFriend(ctx context.Context, fromUserID, toUserID, reqMsg, ex string) error {
	_, err := g.client.ApplyToAddFriend(ctx, &relation.ApplyToAddFriendReq{
		FromUserID: fromUserID,
		ToUserID:   toUserID,
		ReqMsg:     reqMsg,
		Ex:         ex,
	})
	return err
}

// GRPCGroupService 通过既有群组 gRPC 服务实现 GroupService。
type GRPCGroupService struct {
	client pbgroup.GroupClient
	bans   GroupBanChecker
}

func NewGRPCGroupService(client pbgroup.GroupClient, bans GroupBanChecker) *GRPCGroupService {
	return &GRPCGroupService{client: client, bans: bans}
}

func (g *GRPCGroupService) GetGroupPublicInfo(ctx context.Context, groupID string) (*GroupProfile, error) {
	resp, err := g.client.GetGroupsInfo(ctx, &pbgroup.GetGroupsInfoReq{GroupIDs: []string{groupID}})
	if err != nil {
		return nil, err
	}
	if resp == nil || len(resp.GroupInfos) == 0 {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	info := resp.GroupInfos[0]
	if info.GroupID == "" {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	return &GroupProfile{
		GroupID:          info.GroupID,
		GroupName:        info.GroupName,
		FaceURL:          info.FaceURL,
		Notification:     info.Notification,
		Introduction:     info.Introduction,
		OwnerUserID:      info.OwnerUserID,
		MemberCount:      int(info.MemberCount),
		Status:           info.Status,
		NeedVerification: info.NeedVerification,
	}, nil
}

func (g *GRPCGroupService) GetGroupMemberRole(ctx context.Context, groupID, userID string) (int32, bool, error) {
	resp, err := g.client.GetGroupMembersInfo(ctx, &pbgroup.GetGroupMembersInfoReq{GroupID: groupID, UserIDs: []string{userID}})
	if err != nil {
		// 非群成员查询成员信息会被 group 服务以无权限拒绝，语义上等价于“不是成员”。
		if errors.Is(err, servererrs.ErrNoPermission) {
			return 0, false, nil
		}
		if errors.Is(err, servererrs.ErrGroupIDNotFound) || errors.Is(err, servererrs.ErrRecordNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	for _, member := range resp.Members {
		if member.UserID == userID {
			return member.RoleLevel, true, nil
		}
	}
	return 0, false, nil
}

func (g *GRPCGroupService) GetGroupMemberCount(ctx context.Context, groupID string) (int, error) {
	profile, err := g.GetGroupPublicInfo(ctx, groupID)
	if err != nil {
		return 0, err
	}
	return profile.MemberCount, nil
}

func (g *GRPCGroupService) IsGroupMember(ctx context.Context, groupID, userID string) (bool, error) {
	_, isMember, err := g.GetGroupMemberRole(ctx, groupID, userID)
	return isMember, err
}

func (g *GRPCGroupService) IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error) {
	if g.bans == nil {
		return false, nil
	}
	return g.bans.IsGroupBanned(ctx, groupID, userID)
}

type qrJoinEx struct {
	QRForceApproval bool   `json:"qr_force_approval,omitempty"`
	ClientEx        string `json:"client_ex,omitempty"`
}

func (g *GRPCGroupService) JoinGroup(ctx context.Context, userID, groupID, reqMsg, ex string, forceApproval bool) (*JoinGroupResult, error) {
	joinEx := ex
	if forceApproval {
		buf, err := json.Marshal(qrJoinEx{QRForceApproval: true, ClientEx: ex})
		if err != nil {
			return nil, err
		}
		joinEx = string(buf)
	}
	_, err := g.client.JoinGroup(ctx, &pbgroup.JoinGroupReq{
		GroupID:       groupID,
		ReqMessage:    reqMsg,
		JoinSource:    constant.JoinByQRCode,
		InviterUserID: userID,
		Ex:            joinEx,
	})
	if err != nil {
		return nil, err
	}
	return &JoinGroupResult{NeedApproval: forceApproval}, nil
}
