package qr

import (
	"aim/aim-server/pkg/common/storage/model"

	pbqr "github.com/aim-im/aim-protocol/qr"
)

func inviteToPB(inv *model.InviteCode) *pbqr.InviteCode {
	if inv == nil {
		return nil
	}
	return &pbqr.InviteCode{
		Id:               inv.ID,
		InviteType:       int32(inv.InviteType),
		CreatorUserId:    inv.CreatorUserID,
		TargetId:         inv.TargetID,
		ExpireAt:         inv.ExpireAt,
		UsageLimit:       int32(inv.UsageLimit),
		UsageCount:       int32(inv.UsageCount),
		ApprovalRequired: inv.ApprovalRequired,
		Status:           int32(inv.Status),
		CreatedAt:        inv.CreatedAt,
		UpdatedAt:        inv.UpdatedAt,
	}
}

func createInviteResultToPB(res *CreateInviteResult) *pbqr.CreateInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.CreateInviteResult{
		Token:      res.Token,
		Uri:        res.URI,
		Invite:     inviteToPB(res.Invite),
		Reused:     res.Reused,
		RevokedOld: int32(res.RevokedOld),
	}
}

func userProfileToPB(p *UserProfile) *pbqr.UserProfile {
	if p == nil {
		return nil
	}
	return &pbqr.UserProfile{UserId: p.UserID, Nickname: p.Nickname, FaceUrl: p.FaceURL}
}

func groupProfileToPB(p *GroupProfile) *pbqr.GroupProfile {
	if p == nil {
		return nil
	}
	return &pbqr.GroupProfile{
		GroupId:          p.GroupID,
		GroupName:        p.GroupName,
		FaceUrl:          p.FaceURL,
		Notification:     p.Notification,
		Introduction:     p.Introduction,
		OwnerUserId:      p.OwnerUserID,
		MemberCount:      int32(p.MemberCount),
		Status:           p.Status,
		NeedVerification: p.NeedVerification,
	}
}

func resolveResultToPB(res *ResolveResult) *pbqr.ResolveInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.ResolveInviteResult{
		InviteType:       int32(res.InviteType),
		User:             userProfileToPB(res.User),
		Group:            groupProfileToPB(res.Group),
		ApprovalRequired: res.ApprovalRequired,
		ExpireAt:         res.ExpireAt,
		UsageLimit:       int32(res.UsageLimit),
		RemainingUses:    int32(res.RemainingUses),
	}
}

func acceptFriendResultToPB(res *AcceptFriendInviteResult) *pbqr.AcceptFriendInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.AcceptFriendInviteResult{
		Status:       res.Status,
		TargetUserId: res.TargetUserID,
		NeedApproval: res.NeedApproval,
	}
}

func acceptGroupResultToPB(res *AcceptGroupInviteResult) *pbqr.AcceptGroupInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.AcceptGroupInviteResult{
		Status:       res.Status,
		GroupId:      res.GroupID,
		NeedApproval: res.NeedApproval,
	}
}
