package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"aim/aim-server/internal/qr/model"
	"aim/aim-server/internal/qr/protocol"
	"aim/aim-server/internal/qr/repository"
	"aim/aim-server/pkg/common/servererrs"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
)

const DefaultMaxGroupMembers = 500

// Options QR 服务配置。
type Options struct {
	// BaseURL 用于拼接完整邀请链接；为空时只返回 /invite/{token} 路径。
	BaseURL string
	// MaxGroupMembers 二维码入群的群成员上限；<=0 时使用 DefaultMaxGroupMembers。
	MaxGroupMembers int
	// Now 可注入时钟，便于测试过期逻辑。
	Now func() time.Time
}

func (o Options) nowMs() int64 {
	if o.Now != nil {
		return o.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (o Options) maxGroupMembers() int {
	if o.MaxGroupMembers <= 0 {
		return DefaultMaxGroupMembers
	}
	return o.MaxGroupMembers
}

// UserProfile 好友邀请解析后返回的用户公开资料。
type UserProfile struct {
	UserID   string `json:"user_id"`
	Nickname string `json:"nickname"`
	FaceURL  string `json:"face_url"`
}

// GroupProfile 群邀请解析后返回的群公开资料（不包含群成员列表）。
type GroupProfile struct {
	GroupID          string `json:"group_id"`
	GroupName        string `json:"group_name"`
	FaceURL          string `json:"face_url"`
	Notification     string `json:"notification"`
	Introduction     string `json:"introduction"`
	OwnerUserID      string `json:"owner_user_id"`
	MemberCount      int    `json:"member_count"`
	Status           int32  `json:"status"`
	NeedVerification int32  `json:"need_verification"`
}

// FriendService 复用既有好友业务 Service 的适配接口。
type FriendService interface {
	GetUserPublicInfo(ctx context.Context, userID string) (*UserProfile, error)
	IsFriend(ctx context.Context, userID1, userID2 string) (bool, error)
	IsBlack(ctx context.Context, userID1, userID2 string) (bool, error)
	HasPendingFriendRequest(ctx context.Context, userID1, userID2 string) (bool, error)
	ApplyToAddFriend(ctx context.Context, fromUserID, toUserID, reqMsg, ex string) error
}

// JoinGroupResult 入群业务调用结果。
type JoinGroupResult struct {
	NeedApproval bool
}

// GroupService 复用既有群组业务 Service 的适配接口。
type GroupService interface {
	GetGroupPublicInfo(ctx context.Context, groupID string) (*GroupProfile, error)
	GetGroupMemberRole(ctx context.Context, groupID, userID string) (role int32, isMember bool, err error)
	GetGroupMemberCount(ctx context.Context, groupID string) (int, error)
	IsGroupMember(ctx context.Context, groupID, userID string) (bool, error)
	IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error)
	JoinGroup(ctx context.Context, userID, groupID, reqMsg, ex string, forceApproval bool) (*JoinGroupResult, error)
}

// CreateInviteResult 创建/刷新邀请凭证返回结果，Token 仅在此时返回。
type CreateInviteResult struct {
	Token      string            `json:"token"`
	URI        string            `json:"uri"`
	Invite     *model.InviteCode `json:"invite"`
	Reused     bool              `json:"reused,omitempty"`
	RevokedOld int               `json:"revoked_old,omitempty"`
}

// ResolveResult 解析邀请返回的公开信息。
type ResolveResult struct {
	InviteType       model.InviteType `json:"invite_type"`
	User             *UserProfile     `json:"user,omitempty"`
	Group            *GroupProfile    `json:"group,omitempty"`
	ApprovalRequired bool             `json:"approval_required"`
	ExpireAt         int64            `json:"expire_at"`
	UsageLimit       int              `json:"usage_limit"`
	RemainingUses    int              `json:"remaining_uses"`
}

// CreateGroupInviteInput 创建群邀请参数。
type CreateGroupInviteInput struct {
	GroupID          string
	ExpireAt         int64
	ExpireSeconds    int64
	UsageLimit       int
	ApprovalRequired bool
}

// ListInvitesInput 查询邀请列表参数。
type ListInvitesInput struct {
	Page       int
	PageSize   int
	InviteType *model.InviteType
	Status     *model.InviteStatus
}

// Service 实现 QR 邀请凭证的创建、解析、撤销、列表与好友/入群业务协调。
type Service struct {
	repo    repository.InviteRepository
	friends FriendService
	groups  GroupService
	opts    Options

	tokens      *tokenCache
	friendMu    sync.Mutex
	groupLocks  sync.Map // groupID -> *sync.Mutex
	acceptLocks sync.Map // "friend:viewer|target" -> *sync.Mutex
}

func NewService(repo repository.InviteRepository, friends FriendService, groups GroupService, opts Options) *Service {
	return &Service{
		repo:    repo,
		friends: friends,
		groups:  groups,
		opts:    opts,
		tokens:  newTokenCache(),
	}
}

// tokenCache 仅在 API 进程内存保存刚生成的个人邀请原始 Token，用于复用个人邀请时再次返回二维码内容。
// PostgreSQL 始终只保存 SHA256(token)；进程重启或缓存缺失时由 CreateFriendInvite 轮换生成新 Token。
type tokenCache struct {
	mu     sync.RWMutex
	tokens map[string]cachedToken
}

type cachedToken struct {
	inviteID int64
	token    string
}

func newTokenCache() *tokenCache {
	return &tokenCache{tokens: make(map[string]cachedToken)}
}

func (c *tokenCache) get(creatorUserID string, inviteID int64) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.tokens[creatorUserID]
	if !ok || v.inviteID != inviteID {
		return "", false
	}
	return v.token, true
}

func (c *tokenCache) set(creatorUserID string, inviteID int64, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[creatorUserID] = cachedToken{inviteID: inviteID, token: token}
}

func (c *tokenCache) delete(creatorUserID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, creatorUserID)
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

// CreateFriendInvite 创建当前登录用户的个人好友邀请；已有有效个人邀请时复用。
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
		if cached, ok := s.tokens.get(creatorUserID, created.ID); ok {
			return &CreateInviteResult{Token: cached, URI: s.uri(cached), Invite: created, Reused: true}, nil
		}
		// 进程重启后无法从摘要还原原始 Token：撤销旧凭证并轮换，保证本次返回可用 Token。
		newToken, newInvite, err := s.newInvite(creatorUserID, creatorUserID, model.InviteTypeFriend, 0, 0, false, nowMs)
		if err != nil {
			return nil, err
		}
		revoked, err := s.repo.ReplaceActiveInvites(ctx, creatorUserID, model.InviteTypeFriend, creatorUserID, newInvite, nowMs)
		if err != nil {
			return nil, err
		}
		s.tokens.set(creatorUserID, newInvite.ID, newToken)
		return &CreateInviteResult{Token: newToken, URI: s.uri(newToken), Invite: newInvite, RevokedOld: revoked}, nil
	}
	s.tokens.set(creatorUserID, created.ID, token)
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
	s.tokens.set(creatorUserID, invite.ID, token)
	return &CreateInviteResult{Token: token, URI: s.uri(token), Invite: invite, RevokedOld: revoked}, nil
}

// ResolveInvite 解析 Token 或统一链接，只返回目标公开资料。
func (s *Service) ResolveInvite(ctx context.Context, rawToken string) (*ResolveResult, error) {
	_, inv, err := s.findUsableInvite(ctx, rawToken, 0)
	if err != nil {
		return nil, err
	}
	nowMs := s.opts.nowMs()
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
		if inv.IsExpired(nowMs) {
			return nil, servererrs.ErrInviteExpired.Wrap()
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
		s.tokens.delete(creatorUserID)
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
	filter := repository.ListFilter{
		CreatorUserID: creatorUserID,
		InviteType:    in.InviteType,
		Status:        in.Status,
		Offset:        (page - 1) * pageSize,
		Limit:         pageSize,
	}
	return s.repo.List(ctx, filter)
}
