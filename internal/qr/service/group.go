package service

import (
	"context"
	"errors"
	"fmt"

	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/protocol"
	"aim/aim-server/pkg/common/servererrs"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// AcceptGroupInviteResult 群邀请扫码确认结果。
type AcceptGroupInviteResult struct {
	Status       string `json:"status"` // joined / pending_approval
	GroupID      string `json:"group_id"`
	NeedApproval bool   `json:"need_approval"`
}

func withOperator(ctx context.Context, userID string) context.Context {
	if userID == "" {
		return ctx
	}
	if mcontext.GetOpUserID(ctx) == userID {
		return ctx
	}
	return mcontext.WithOpUserIDContext(ctx, userID)
}

// CreateGroupInvite 创建群邀请：校验群存在、创建者为群主或管理员、有效期与次数限制合法。
func (s *Service) CreateGroupInvite(ctx context.Context, creatorUserID string, in CreateGroupInviteInput) (*CreateInviteResult, error) {
	if creatorUserID == "" || in.GroupID == "" {
		return nil, servererrs.ErrArgs.WrapMsg("creatorUserID/groupID is empty")
	}
	if in.UsageLimit < 0 || in.ExpireSeconds < 0 || (in.ExpireSeconds > 0 && in.ExpireAt > 0) {
		return nil, servererrs.ErrInvalidInviteArgument.Wrap()
	}
	nowMs := s.opts.nowMs()
	expireAt := in.ExpireAt
	if in.ExpireSeconds > 0 {
		expireAt = nowMs + in.ExpireSeconds*1000
	}
	if expireAt < 0 || (expireAt > 0 && expireAt <= nowMs) {
		return nil, servererrs.ErrInvalidInviteArgument.Wrap()
	}

	actx := withOperator(ctx, creatorUserID)
	profile, err := s.groups.GetGroupPublicInfo(actx, in.GroupID)
	if err != nil {
		return nil, mapTargetError(err)
	}
	if profile.Status == constant.GroupStatusDismissed {
		return nil, servererrs.ErrDismissedAlready.Wrap()
	}
	role, isMember, err := s.groups.GetGroupMemberRole(actx, in.GroupID, creatorUserID)
	if err != nil {
		return nil, mapTargetError(err)
	}
	if !isMember || (role != constant.GroupOwner && role != constant.GroupAdmin) {
		return nil, servererrs.ErrInviteNoPermission.Wrap()
	}

	token, invite, err := s.newInvite(creatorUserID, in.GroupID, model.InviteTypeGroup, expireAt, in.UsageLimit, in.ApprovalRequired, nowMs)
	if err != nil {
		return nil, err
	}
	created, err := s.repo.Create(ctx, invite)
	if err != nil {
		return nil, err
	}
	return &CreateInviteResult{Token: token, URI: s.uri(token), Invite: created}, nil
}

// AcceptGroupInvite 群扫码确认：校验群状态、成员数、是否已在群、是否被封禁，
// 原子预占次数后复用既有入群业务；approval_required 或群验证策略需要审核时进入群申请流程。
func (s *Service) AcceptGroupInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*AcceptGroupInviteResult, error) {
	if viewerUserID == "" {
		return nil, servererrs.ErrArgs.WrapMsg("viewerUserID is empty")
	}
	token, invite, err := s.findUsableInvite(ctx, rawToken, model.InviteTypeGroup)
	if err != nil {
		return nil, err
	}
	groupID := invite.TargetID
	if groupID == "" {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	actx := withOperator(ctx, viewerUserID)

	// 同一群在单 API 进程内串行校验与入群，避免并发下重复加入或超过成员上限。
	unlock := s.lockGroup(groupID)
	defer unlock()

	profile, err := s.groups.GetGroupPublicInfo(actx, groupID)
	if err != nil {
		return nil, mapTargetError(err)
	}
	if profile.Status == constant.GroupStatusDismissed {
		return nil, servererrs.ErrDismissedAlready.Wrap()
	}
	if member, err := s.groups.IsGroupMember(actx, groupID, viewerUserID); err != nil {
		return nil, err
	} else if member {
		return nil, servererrs.ErrGroupMemberExists.Wrap()
	}
	if banned, err := s.groups.IsGroupBanned(actx, groupID, viewerUserID); err != nil {
		return nil, err
	} else if banned {
		return nil, servererrs.ErrGroupMemberBanned.Wrap()
	}
	count, err := s.groups.GetGroupMemberCount(actx, groupID)
	if err != nil {
		return nil, err
	}
	if count >= s.opts.maxGroupMembers() {
		return nil, servererrs.ErrGroupFull.Wrap()
	}

	needApproval := invite.ApprovalRequired || profile.NeedVerification != constant.Directly
	action := model.InviteActionGroupJoin
	if needApproval {
		action = model.InviteActionGroupApply
	}
	nowMs := s.opts.nowMs()
	reserved, err := s.repo.ReserveUsage(ctx, protocol.HashToken(token), viewerUserID, action, nowMs)
	if err != nil {
		return nil, err
	}
	refund := func() {
		if rerr := s.repo.RefundUsage(ctx, reserved.UsageID, s.opts.nowMs()); rerr != nil {
			log.ZWarn(ctx, "qr group invite refund usage failed", rerr, "usageID", reserved.UsageID)
		}
	}

	if _, err := s.groups.JoinGroup(actx, viewerUserID, groupID, reqMsg, ex, invite.ApprovalRequired); err != nil {
		// 不确定失败（如超时）：若成员关系已经建立则视为成功，否则退还预占次数。
		if member, checkErr := s.groups.IsGroupMember(actx, groupID, viewerUserID); checkErr == nil && member {
			s.completeUsage(ctx, reserved.UsageID, fmt.Sprintf("group_join:%s:%s", groupID, viewerUserID))
			return &AcceptGroupInviteResult{Status: "joined", GroupID: groupID, NeedApproval: false}, nil
		}
		refund()
		return nil, mapGroupBusinessError(err)
	}
	status := "joined"
	if needApproval {
		status = "pending_approval"
	}
	s.completeUsage(ctx, reserved.UsageID, fmt.Sprintf("%s:%s:%s", action, groupID, viewerUserID))
	return &AcceptGroupInviteResult{Status: status, GroupID: groupID, NeedApproval: needApproval}, nil
}

func mapGroupBusinessError(err error) error {
	switch {
	case errors.Is(err, servererrs.ErrArgs):
		return servererrs.ErrGroupMemberExists.Wrap()
	case errors.Is(err, servererrs.ErrDismissedAlready):
		return servererrs.ErrDismissedAlready.Wrap()
	case errors.Is(err, servererrs.ErrGroupIDNotFound):
		return servererrs.ErrInviteTargetNotFound.Wrap()
	default:
		return err
	}
}
