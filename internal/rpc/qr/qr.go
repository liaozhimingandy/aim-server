package qr

import (
	"context"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/cache/redis"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/rpcli"

	pbgroup "github.com/aim-im/aim-protocol/group"
	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/aim-im/aim-protocol/relation"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/mcontext"
	"google.golang.org/grpc"
)

// Config 是独立 aim-rpc-qr 进程配置。
type Config struct {
	RpcConfig      config.QR
	RedisConfig    config.Redis
	PostgresConfig config.Postgres
	Share          config.Share
	Discovery      config.Discovery
}

// Server 实现 aim.qr.QR gRPC 服务，内部复用好友/群组/用户 RPC、共享 PostgreSQL 与 Redis。
type Server struct {
	pbqr.UnimplementedQRServer
	svc *Service
}

func NewServer(svc *Service) *Server {
	return &Server{svc: svc}
}

// Start 装配 QR RPC 服务并注册到 gRPC Server。
func Start(ctx context.Context, cfg *Config, client discovery.SvcDiscoveryRegistry, server *grpc.Server) error {
	pgdb, err := pg.OpenShared(ctx, cfg.PostgresConfig)
	if err != nil {
		return err
	}
	rdb, err := redisutil.NewRedisClient(ctx, cfg.RedisConfig.Build())
	if err != nil {
		return err
	}
	userConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.User)
	if err != nil {
		return err
	}
	friendConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Friend)
	if err != nil {
		return err
	}
	groupConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Group)
	if err != nil {
		return err
	}

	inviteDB := pg.NewInvite(pgdb)
	friends := NewGRPCFriendService(relation.NewFriendClient(friendConn), rpcli.NewUserClient(userConn))
	groups := NewGRPCGroupService(pbgroup.NewGroupClient(groupConn), inviteDB)
	opts := OptionsFromEnv(Options{TokenCache: redis.NewQRInviteTokenCache(rdb)})
	svc := NewService(inviteDB, friends, groups, opts)
	pbqr.RegisterQRServer(server, NewServer(svc))
	return nil
}

func opUserID(ctx context.Context) (string, error) {
	userID := mcontext.GetOpUserID(ctx)
	if userID == "" {
		return "", servererrs.ErrTokenInvalid.WrapMsg("op user id is empty")
	}
	return userID, nil
}

func (s *Server) CreateFriendInvite(ctx context.Context, _ *pbqr.CreateFriendInviteReq) (*pbqr.CreateFriendInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.CreateFriendInvite(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &pbqr.CreateFriendInviteResp{Result: createInviteResultToPB(res)}, nil
}

func (s *Server) RefreshFriendInvite(ctx context.Context, _ *pbqr.RefreshFriendInviteReq) (*pbqr.RefreshFriendInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.RefreshFriendInvite(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &pbqr.RefreshFriendInviteResp{Result: createInviteResultToPB(res)}, nil
}

func (s *Server) CreateGroupInvite(ctx context.Context, req *pbqr.CreateGroupInviteReq) (*pbqr.CreateGroupInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.CreateGroupInvite(ctx, userID, CreateGroupInviteInput{
		GroupID:          req.GroupId,
		ExpireAt:         req.ExpireAt,
		ExpireSeconds:    req.ExpireSeconds,
		UsageLimit:       int(req.UsageLimit),
		ApprovalRequired: req.ApprovalRequired,
	})
	if err != nil {
		return nil, err
	}
	return &pbqr.CreateGroupInviteResp{Result: createInviteResultToPB(res)}, nil
}

func (s *Server) ResolveInvite(ctx context.Context, req *pbqr.ResolveInviteReq) (*pbqr.ResolveInviteResp, error) {
	res, err := s.svc.ResolveInvite(ctx, req.Token)
	if err != nil {
		return nil, err
	}
	return &pbqr.ResolveInviteResp{Result: resolveResultToPB(res)}, nil
}

func (s *Server) AcceptFriendInvite(ctx context.Context, req *pbqr.AcceptFriendInviteReq) (*pbqr.AcceptFriendInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.AcceptFriendInvite(ctx, userID, req.Token, req.ReqMsg, req.Ex)
	if err != nil {
		return nil, err
	}
	return &pbqr.AcceptFriendInviteResp{Result: acceptFriendResultToPB(res)}, nil
}

func (s *Server) AcceptGroupInvite(ctx context.Context, req *pbqr.AcceptGroupInviteReq) (*pbqr.AcceptGroupInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.AcceptGroupInvite(ctx, userID, req.Token, req.ReqMsg, req.Ex)
	if err != nil {
		return nil, err
	}
	return &pbqr.AcceptGroupInviteResp{Result: acceptGroupResultToPB(res)}, nil
}

func (s *Server) RevokeInvite(ctx context.Context, req *pbqr.RevokeInviteReq) (*pbqr.RevokeInviteResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.RevokeInvite(ctx, userID, req.Id); err != nil {
		return nil, err
	}
	return &pbqr.RevokeInviteResp{}, nil
}

func (s *Server) GetInviteList(ctx context.Context, req *pbqr.GetInviteListReq) (*pbqr.GetInviteListResp, error) {
	userID, err := opUserID(ctx)
	if err != nil {
		return nil, err
	}
	in := ListInvitesInput{Page: int(req.Page), PageSize: int(req.PageSize)}
	if req.InviteType != 0 {
		t := model.InviteType(req.InviteType)
		in.InviteType = &t
	}
	if req.Status != 0 {
		st := model.InviteStatus(req.Status)
		in.Status = &st
	}
	total, list, err := s.svc.GetInviteList(ctx, userID, in)
	if err != nil {
		return nil, err
	}
	out := make([]*pbqr.InviteCode, 0, len(list))
	for _, inv := range list {
		out = append(out, inviteToPB(inv))
	}
	return &pbqr.GetInviteListResp{Total: total, List: out}, nil
}
