package qr

import (
	"context"
	"errors"
	"sync"

	"aim/aim-server/internal/rpc/qr/protocol"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/cache"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
)

// Service 实现 QR 邀请凭证的创建、解析、撤销、列表与好友/入群业务协调。
type Service struct {
	repo    database.Invite
	friends FriendService
	groups  GroupService
	opts    Options
	tokens  cache.InviteTokenCache

	friendMu    sync.Mutex
	groupLocks  sync.Map // groupID -> *sync.Mutex
	acceptLocks sync.Map // "friend:viewer|target" -> *sync.Mutex
}

func NewService(repo database.Invite, friends FriendService, groups GroupService, opts Options) *Service {
	tokens := opts.TokenCache
	if tokens == nil {
		tokens = newMemoryInviteTokenCache()
	}
	return &Service{
		repo:    repo,
		friends: friends,
		groups:  groups,
		opts:    opts,
		tokens:  tokens,
	}
}

func (s *Service) setFriendToken(ctx context.Context, creatorUserID string, inviteID int64, token string) {
	if err := s.tokens.SetFriendToken(ctx, creatorUserID, inviteID, token); err != nil {
		log.ZWarn(ctx, "qr cache friend invite token failed", err, "inviteID", inviteID)
	}
}

func (s *Service) deleteFriendToken(ctx context.Context, creatorUserID string) {
	if err := s.tokens.DeleteFriendToken(ctx, creatorUserID); err != nil {
		log.ZWarn(ctx, "qr delete cached friend invite token failed", err, "creatorUserID", creatorUserID)
	}
}

func (s *Service) uri(token string) string {
	if s.opts.BaseURL != "" {
		return protocol.BuildInviteURL(s.opts.BaseURL, token)
	}
	return protocol.BuildInviteURI(token)
}

func (s *Service) lockGroup(groupID string) func() {
	return lockMapKey(&s.groupLocks, "group:"+groupID)
}

func (s *Service) lockFriendAccept(viewerUserID, targetUserID string) func() {
	return lockMapKey(&s.acceptLocks, "friend:"+viewerUserID+"|"+targetUserID)
}

func lockMapKey(locks *sync.Map, key string) func() {
	value, _ := locks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func inviteStateError(inv *model.InviteCode, nowMs int64) error {
	switch inv.Status {
	case model.InviteStatusRevoked:
		return servererrs.ErrInviteRevoked.Wrap()
	case model.InviteStatusExpired:
		return servererrs.ErrInviteExpired.Wrap()
	case model.InviteStatusExhausted:
		return servererrs.ErrInviteExhausted.Wrap()
	}
	if inv.IsExpired(nowMs) {
		return servererrs.ErrInviteExpired.Wrap()
	}
	if inv.IsExhausted() {
		return servererrs.ErrInviteExhausted.Wrap()
	}
	return nil
}

// findUsableInvite 校验 Token 并将状态校验统一收口。
func (s *Service) findUsableInvite(ctx context.Context, rawToken string, expected model.InviteType) (token string, inv *model.InviteCode, err error) {
	token, err = protocol.ParseInviteURI(rawToken)
	if err != nil {
		return "", nil, err
	}
	inv, err = s.repo.FindByCodeHash(ctx, protocol.HashToken(token))
	if err != nil {
		return "", nil, err
	}
	if expected != 0 && inv.InviteType != expected {
		return "", nil, servererrs.ErrInvalidInviteType.Wrap()
	}
	nowMs := s.opts.nowMs()
	if inv.Status == model.InviteStatusActive && inv.IsExpired(nowMs) {
		if err := s.repo.MarkExpired(ctx, inv.ID, nowMs); err != nil {
			log.ZWarn(ctx, "qr invite mark expired failed", err, "inviteID", inv.ID)
		}
		inv.Status = model.InviteStatusExpired
		inv.UpdatedAt = nowMs
		return "", nil, servererrs.ErrInviteExpired.Wrap()
	}
	if err := inviteStateError(inv, nowMs); err != nil {
		return "", nil, err
	}
	return token, inv, nil
}

func (s *Service) newInvite(creatorID, targetID string, inviteType model.InviteType, expireAt int64, usageLimit int, approvalRequired bool, nowMs int64) (token string, invite *model.InviteCode, err error) {
	token, err = protocol.GenerateToken()
	if err != nil {
		return "", nil, errs.Wrap(err)
	}
	invite = &model.InviteCode{
		CodeHash:         protocol.HashToken(token),
		InviteType:       inviteType,
		CreatorUserID:    creatorID,
		TargetID:         targetID,
		ExpireAt:         expireAt,
		UsageLimit:       usageLimit,
		UsageCount:       0,
		ApprovalRequired: approvalRequired,
		Status:           model.InviteStatusActive,
		CreatedAt:        nowMs,
		UpdatedAt:        nowMs,
	}
	return token, invite, nil
}

// CreateFriendInvite 创建当前登录用户的个人好友邀请；已有有效个人邀请且缓存命中时复用。
func (s *Service) CreateFriendInvite(ctx context.Context, creatorUserID string) (*CreateInviteResult, error) {
	if creatorUserID == "" {
		return nil, servererrs.ErrArgs.WrapMsg("creatorUserID is empty")
	}
	s.friendMu.Lock()
	defer s.friendMu.Unlock()

	nowMs := s.opts.nowMs()
	token, invite, err := s.newInvite(creatorUserID, creatorUserID, model.InviteTypeFriend, 0, 0, false, nowMs)
	if err != nil {
		return nil, err
	}
	created, reused, err := s.repo.GetOrCreateFriendInvite(ctx, invite, nowMs)
	if err != nil {
		return nil, err
	}
	if reused {
		cachedID, cachedToken, ok, cacheErr := s.tokens.GetFriendToken(ctx, creatorUserID)
		if cacheErr != nil {
			log.ZWarn(ctx, "qr read cached friend invite token failed", cacheErr, "inviteID", created.ID)
		} else if ok && cachedID == created.ID {
			return &CreateInviteResult{Token: cachedToken, URI: s.uri(cachedToken), Invite: created, Reused: true}, nil
		}
		// 缓存缺失时无法从摘要还原原始 Token：撤销旧凭证并轮换，保证本次返回可用 Token。
		newToken, newInvite, err := s.newInvite(creatorUserID, creatorUserID, model.InviteTypeFriend, 0, 0, false, nowMs)
		if err != nil {
			return nil, err
		}
		revoked, err := s.repo.ReplaceActiveInvites(ctx, creatorUserID, model.InviteTypeFriend, creatorUserID, newInvite, nowMs)
		if err != nil {
			return nil, err
		}
		s.setFriendToken(ctx, creatorUserID, newInvite.ID, newToken)
		return &CreateInviteResult{Token: newToken, URI: s.uri(newToken), Invite: newInvite, RevokedOld: revoked}, nil
	}
	s.setFriendToken(ctx, creatorUserID, created.ID, token)
	return &CreateInviteResult{Token: token, URI: s.uri(token), Invite: created}, nil
}

// RefreshFriendInvite 撤销旧个人邀请并生成新凭证。
func (s *Service) RefreshFriendInvite(ctx context.Context, creatorUserID string) (*CreateInviteResult, error) {
	if creatorUserID == "" {
		return nil, servererrs.ErrArgs.WrapMsg("creatorUserID is empty")
	}
	s.friendMu.Lock()
	defer s.friendMu.Unlock()

	nowMs := s.opts.nowMs()
	token, invite, err := s.newInvite(creatorUserID, creatorUserID, model.InviteTypeFriend, 0, 0, false, nowMs)
	if err != nil {
		return nil, err
	}
	revoked, err := s.repo.ReplaceActiveInvites(ctx, creatorUserID, model.InviteTypeFriend, creatorUserID, invite, nowMs)
	if err != nil {
		return nil, err
	}
	s.setFriendToken(ctx, creatorUserID, invite.ID, token)
	return &CreateInviteResult{Token: token, URI: s.uri(token), Invite: invite, RevokedOld: revoked}, nil
}

// ResolveInvite 解析 Token 或统一链接，只返回目标公开资料。
func (s *Service) ResolveInvite(ctx context.Context, rawToken string) (*ResolveResult, error) {
	_, inv, err := s.findUsableInvite(ctx, rawToken, 0)
	if err != nil {
		return nil, err
	}
	res := &ResolveResult{
		InviteType:       inv.InviteType,
		ApprovalRequired: inv.ApprovalRequired,
		ExpireAt:         inv.ExpireAt,
		UsageLimit:       inv.UsageLimit,
		RemainingUses:    remainingUses(inv),
	}
	switch inv.InviteType {
	case model.InviteTypeFriend:
		profile, err := s.friends.GetUserPublicInfo(ctx, inv.TargetID)
		if err != nil {
			return nil, mapTargetError(err)
		}
		res.User = profile
		res.ApprovalRequired = false
	case model.InviteTypeGroup:
		profile, err := s.groups.GetGroupPublicInfo(ctx, inv.TargetID)
		if err != nil {
			return nil, mapTargetError(err)
		}
		if profile.Status == constant.GroupStatusDismissed {
			return nil, servererrs.ErrDismissedAlready.Wrap()
		}
		res.Group = profile
		res.ApprovalRequired = inv.ApprovalRequired || profile.NeedVerification != constant.Directly
	default:
		return nil, servererrs.ErrInvalidInviteType.Wrap()
	}
	return res, nil
}

func remainingUses(inv *model.InviteCode) int {
	if inv.UsageLimit == 0 {
		return -1
	}
	left := inv.UsageLimit - inv.UsageCount
	if left < 0 {
		left = 0
	}
	return left
}

func mapTargetError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, servererrs.ErrInviteTargetNotFound) || errors.Is(err, servererrs.ErrUserIDNotFound) || errors.Is(err, servererrs.ErrGroupIDNotFound) || errors.Is(err, servererrs.ErrRecordNotFound) {
		return servererrs.ErrInviteTargetNotFound.Wrap()
	}
	return err
}

// RevokeInvite 撤销本人创建的邀请凭证。
func (s *Service) RevokeInvite(ctx context.Context, creatorUserID string, inviteID int64) error {
	if creatorUserID == "" || inviteID <= 0 {
		return servererrs.ErrArgs.WrapMsg("creatorUserID/inviteID invalid")
	}
	inv, err := s.repo.Revoke(ctx, inviteID, creatorUserID, s.opts.nowMs())
	if err != nil {
		return err
	}
	if inv.InviteType == model.InviteTypeFriend && inv.TargetID == creatorUserID {
		s.deleteFriendToken(ctx, creatorUserID)
	}
	return nil
}

// GetInviteList 分页查询当前登录用户创建的邀请凭证。
func (s *Service) GetInviteList(ctx context.Context, creatorUserID string, in ListInvitesInput) (int64, []*model.InviteCode, error) {
	if creatorUserID == "" {
		return 0, nil, servererrs.ErrArgs.WrapMsg("creatorUserID is empty")
	}
	if in.InviteType != nil && !in.InviteType.Valid() {
		return 0, nil, servererrs.ErrInvalidInviteType.Wrap()
	}
	if in.Status != nil && !in.Status.Valid() {
		return 0, nil, servererrs.ErrInvalidInviteArgument.Wrap()
	}
	page, pageSize := in.Page, in.PageSize
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	filter := database.InviteListFilter{
		CreatorUserID: creatorUserID,
		InviteType:    in.InviteType,
		Status:        in.Status,
		Offset:        (page - 1) * pageSize,
		Limit:         pageSize,
	}
	return s.repo.List(ctx, filter)
}
