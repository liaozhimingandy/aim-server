package rpc

import (
	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/service"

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

func inviteFromPB(inv *pbqr.InviteCode) *model.InviteCode {
	if inv == nil {
		return nil
	}
	return &model.InviteCode{
		ID:               inv.Id,
		InviteType:       model.InviteType(inv.InviteType),
		CreatorUserID:    inv.CreatorUserId,
		TargetID:         inv.TargetId,
		ExpireAt:         inv.ExpireAt,
		UsageLimit:       int(inv.UsageLimit),
		UsageCount:       int(inv.UsageCount),
		ApprovalRequired: inv.ApprovalRequired,
		Status:           model.InviteStatus(inv.Status),
		CreatedAt:        inv.CreatedAt,
		UpdatedAt:        inv.UpdatedAt,
	}
}

func createInviteResultToPB(res *service.CreateInviteResult) *pbqr.CreateInviteResult {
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

func createInviteResultFromPB(res *pbqr.CreateInviteResult) *service.CreateInviteResult {
	if res == nil {
		return nil
	}
	return &service.CreateInviteResult{
		Token:      res.Token,
		URI:        res.Uri,
		Invite:     inviteFromPB(res.Invite),
		Reused:     res.Reused,
		RevokedOld: int(res.RevokedOld),
	}
}

func userProfileToPB(p *service.UserProfile) *pbqr.UserProfile {
	if p == nil {
		return nil
	}
	return &pbqr.UserProfile{UserId: p.UserID, Nickname: p.Nickname, FaceUrl: p.FaceURL}
}

func userProfileFromPB(p *pbqr.UserProfile) *service.UserProfile {
	if p == nil {
		return nil
	}
	return &service.UserProfile{UserID: p.UserId, Nickname: p.Nickname, FaceURL: p.FaceUrl}
}

func groupProfileToPB(p *service.GroupProfile) *pbqr.GroupProfile {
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

func groupProfileFromPB(p *pbqr.GroupProfile) *service.GroupProfile {
	if p == nil {
		return nil
	}
	return &service.GroupProfile{
		GroupID:          p.GroupId,
		GroupName:        p.GroupName,
		FaceURL:          p.FaceUrl,
		Notification:     p.Notification,
		Introduction:     p.Introduction,
		OwnerUserID:      p.OwnerUserId,
		MemberCount:      int(p.MemberCount),
		Status:           p.Status,
		NeedVerification: p.NeedVerification,
	}
}

func resolveResultToPB(res *service.ResolveResult) *pbqr.ResolveInviteResult {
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

func resolveResultFromPB(res *pbqr.ResolveInviteResult) *service.ResolveResult {
	if res == nil {
		return nil
	}
	return &service.ResolveResult{
		InviteType:       model.InviteType(res.InviteType),
		User:             userProfileFromPB(res.User),
		Group:            groupProfileFromPB(res.Group),
		ApprovalRequired: res.ApprovalRequired,
		ExpireAt:         res.ExpireAt,
		UsageLimit:       int(res.UsageLimit),
		RemainingUses:    int(res.RemainingUses),
	}
}

func acceptFriendResultToPB(res *service.AcceptFriendInviteResult) *pbqr.AcceptFriendInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.AcceptFriendInviteResult{
		Status:       res.Status,
		TargetUserId: res.TargetUserID,
		NeedApproval: res.NeedApproval,
	}
}

func acceptFriendResultFromPB(res *pbqr.AcceptFriendInviteResult) *service.AcceptFriendInviteResult {
	if res == nil {
		return nil
	}
	return &service.AcceptFriendInviteResult{
		Status:       res.Status,
		TargetUserID: res.TargetUserId,
		NeedApproval: res.NeedApproval,
	}
}

func acceptGroupResultToPB(res *service.AcceptGroupInviteResult) *pbqr.AcceptGroupInviteResult {
	if res == nil {
		return nil
	}
	return &pbqr.AcceptGroupInviteResult{
		Status:       res.Status,
		GroupId:      res.GroupID,
		NeedApproval: res.NeedApproval,
	}
}

func acceptGroupResultFromPB(res *pbqr.AcceptGroupInviteResult) *service.AcceptGroupInviteResult {
	if res == nil {
		return nil
	}
	return &service.AcceptGroupInviteResult{
		Status:       res.Status,
		GroupID:      res.GroupId,
		NeedApproval: res.NeedApproval,
	}
}
