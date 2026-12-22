package qr

import (
	"context"
	"errors"
	"fmt"

	"aim/aim-server/internal/rpc/qr/protocol"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/model"

	"github.com/aim-im/aim-tools/log"
)

// AcceptFriendInviteResult 好友扫码确认结果。
type AcceptFriendInviteResult struct {
	Status       string `json:"status"` // applied
	TargetUserID string `json:"target_user_id"`
	NeedApproval bool   `json:"need_approval"`
}

// AcceptFriendInvite 好友扫码确认：校验凭证与关系状态，通过既有好友申请 Service 发起申请，
// 不直接建立好友关系。次数预占在数据库事务中原子完成，业务失败时退还预占次数。
func (s *Service) AcceptFriendInvite(ctx context.Context, viewerUserID, rawToken, reqMsg, ex string) (*AcceptFriendInviteResult, error) {
	if viewerUserID == "" {
		return nil, servererrs.ErrArgs.WrapMsg("viewerUserID is empty")
	}
	token, invite, err := s.findUsableInvite(ctx, rawToken, model.InviteTypeFriend)
	if err != nil {
		return nil, err
	}
	targetUserID := invite.TargetID
	if targetUserID == "" {
		return nil, servererrs.ErrInviteTargetNotFound.Wrap()
	}
	if targetUserID == viewerUserID {
		return nil, servererrs.ErrCanNotAddYourself.Wrap()
	}

	// 同一用户对同一目标的重复提交在单进程内串行执行，避免并发重复消耗次数或重复申请。
	unlock := s.lockFriendAccept(viewerUserID, targetUserID)
	defer unlock()

	if friend, err := s.friends.IsFriend(ctx, viewerUserID, targetUserID); err != nil {
		return nil, err
	} else if friend {
		return nil, servererrs.ErrRelationshipAlready.Wrap()
	}
	if blocked, err := s.friends.IsBlack(ctx, viewerUserID, targetUserID); err != nil {
		return nil, err
	} else if blocked {
		return nil, servererrs.ErrBlockedByPeer.Wrap()
	}
	if pending, err := s.friends.HasPendingFriendRequest(ctx, viewerUserID, targetUserID); err != nil {
		return nil, err
	} else if pending {
		return nil, servererrs.ErrFriendRequestExists.Wrap()
	}

	nowMs := s.opts.nowMs()
	reserved, err := s.repo.ReserveUsage(ctx, protocol.HashToken(token), viewerUserID, model.InviteActionFriendApply, nowMs)
	if err != nil {
		return nil, err
	}
	refund := func() {
		if rerr := s.repo.RefundUsage(ctx, reserved.UsageID, s.opts.nowMs()); rerr != nil {
			log.ZWarn(ctx, "qr friend invite refund usage failed", rerr, "usageID", reserved.UsageID)
		}
	}

	if err := s.friends.ApplyToAddFriend(ctx, viewerUserID, targetUserID, reqMsg, ex); err != nil {
		// 网络异常等不确定失败：先核对业务状态，若申请实际已创建则不退还次数。
		if s.friendBusinessApplied(ctx, viewerUserID, targetUserID, err) {
			s.completeUsage(ctx, reserved.UsageID, fmt.Sprintf("friend_apply:%s:%s", viewerUserID, targetUserID))
			return &AcceptFriendInviteResult{Status: "applied", TargetUserID: targetUserID, NeedApproval: true}, nil
		}
		refund()
		return nil, mapFriendBusinessError(err)
	}
	s.completeUsage(ctx, reserved.UsageID, fmt.Sprintf("friend_apply:%s:%s", viewerUserID, targetUserID))
	return &AcceptFriendInviteResult{Status: "applied", TargetUserID: targetUserID, NeedApproval: true}, nil
}

func (s *Service) completeUsage(ctx context.Context, usageID int64, businessID string) {
	if err := s.repo.CompleteUsage(ctx, usageID, businessID, s.opts.nowMs()); err != nil {
		log.ZWarn(ctx, "qr invite complete usage failed", err, "usageID", usageID)
	}
}

func (s *Service) friendBusinessApplied(ctx context.Context, viewerUserID, targetUserID string, applyErr error) bool {
	if isKnownFriendBusinessError(applyErr) {
		return false
	}
	if pending, err := s.friends.HasPendingFriendRequest(ctx, viewerUserID, targetUserID); err == nil && pending {
		return true
	}
	if friend, err := s.friends.IsFriend(ctx, viewerUserID, targetUserID); err == nil && friend {
		return true
	}
	return false
}

func isKnownFriendBusinessError(err error) bool {
	return errors.Is(err, servererrs.ErrRelationshipAlready) ||
		errors.Is(err, servererrs.ErrBlockedByPeer) ||
		errors.Is(err, servererrs.ErrCanNotAddYourself)
}

func mapFriendBusinessError(err error) error {
	switch {
	case errors.Is(err, servererrs.ErrRelationshipAlready):
		return servererrs.ErrRelationshipAlready.Wrap()
	case errors.Is(err, servererrs.ErrBlockedByPeer):
		return servererrs.ErrBlockedByPeer.Wrap()
	case errors.Is(err, servererrs.ErrCanNotAddYourself):
		return servererrs.ErrCanNotAddYourself.Wrap()
	case errors.Is(err, servererrs.ErrUserIDNotFound):
		return servererrs.ErrInviteTargetNotFound.Wrap()
	default:
		return err
	}
}
