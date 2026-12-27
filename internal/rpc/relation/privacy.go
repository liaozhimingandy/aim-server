// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package relation

import (
	"context"

	"aim/aim-server/pkg/authverify"
	"aim/aim-server/pkg/common/storage/controller"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/privacy"
	"github.com/aim-im/aim-tools/errs"
)

// privacyServer 实现陌生人消息策略与陌生人消息请求的读写。
// 权限判断的唯一权威实现是 CheckStrangerMsgPermission，发送链路上的所有入口
// （WebSocket、HTTP send_msg、服务端通知代发之外的私聊）都必须经由它。
type privacyServer struct {
	privacy.UnimplementedPrivacyServer
	privacyDB database.Privacy
	friendDB  controller.FriendDatabase
	blackDB   controller.BlackDatabase
	config    *Config
}

func newPrivacyServer(privacyDB database.Privacy, friendDB controller.FriendDatabase, blackDB controller.BlackDatabase, config *Config) *privacyServer {
	return &privacyServer{privacyDB: privacyDB, friendDB: friendDB, blackDB: blackDB, config: config}
}

func (s *privacyServer) GetStrangerMsgPolicy(ctx context.Context, req *privacy.GetStrangerMsgPolicyReq) (*privacy.GetStrangerMsgPolicyResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, s.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	policy, err := s.privacyDB.GetPolicy(ctx, req.UserID, constant.StrangerMsgPolicyRequest)
	if err != nil {
		return nil, err
	}
	return &privacy.GetStrangerMsgPolicyResp{Policy: policy}, nil
}

func (s *privacyServer) SetStrangerMsgPolicy(ctx context.Context, req *privacy.SetStrangerMsgPolicyReq) (*privacy.SetStrangerMsgPolicyResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, s.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	if req.Policy < constant.StrangerMsgPolicyFriendsOnly || req.Policy > constant.StrangerMsgPolicyEveryone {
		return nil, errs.ErrArgs.WrapMsg("invalid stranger msg policy")
	}
	if err := s.privacyDB.SetPolicy(ctx, req.UserID, req.Policy); err != nil {
		return nil, err
	}
	return &privacy.SetStrangerMsgPolicyResp{Policy: req.Policy}, nil
}

func (s *privacyServer) GetStrangerMsgRequests(ctx context.Context, req *privacy.GetStrangerMsgRequestsReq) (*privacy.GetStrangerMsgRequestsResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.UserID, s.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	list, err := s.privacyDB.ListRequests(ctx, req.UserID, req.Statuses)
	if err != nil {
		return nil, err
	}
	resp := &privacy.GetStrangerMsgRequestsResp{}
	for _, r := range list {
		resp.Requests = append(resp.Requests, &privacy.StrangerMsgRequestInfo{
			FromUserID: r.FromUserID,
			ToUserID:   r.ToUserID,
			Status:     r.Status,
			MsgCount:   r.MsgCount,
			CreateTime: r.CreateTime.UnixMilli(),
			UpdateTime: r.UpdateTime.UnixMilli(),
		})
	}
	return resp, nil
}

func (s *privacyServer) RespondStrangerMsgRequest(ctx context.Context, req *privacy.RespondStrangerMsgRequestReq) (*privacy.RespondStrangerMsgRequestResp, error) {
	if err := authverify.CheckAccessV3(ctx, req.ToUserID, s.config.Share.IMAdminUserID); err != nil {
		return nil, err
	}
	if req.FromUserID == "" || req.FromUserID == req.ToUserID {
		return nil, errs.ErrArgs.WrapMsg("invalid fromUserID")
	}
	var status int32
	switch req.HandleResult {
	case constant.StrangerMsgRequestHandleAccept:
		status = constant.StrangerMsgRequestAccepted
	case constant.StrangerMsgRequestHandleReject:
		status = constant.StrangerMsgRequestRejected
	case constant.StrangerMsgRequestHandleBlock:
		status = constant.StrangerMsgRequestBlocked
		// 屏蔽与好友黑名单共用 blacklist 表，避免维护两套拉黑数据。
		if err := s.blackDB.Create(ctx, []*model.Black{{
			OwnerUserID:    req.ToUserID,
			BlockUserID:    req.FromUserID,
			AddSource:      constant.BecomeFriendByImport, // 复用既有枚举，仅作来源标记
			OperatorUserID: req.ToUserID,
		}}); err != nil {
			return nil, err
		}
	default:
		return nil, errs.ErrArgs.WrapMsg("invalid handleResult")
	}
	if err := s.privacyDB.SetRequestStatus(ctx, req.FromUserID, req.ToUserID, status); err != nil {
		return nil, err
	}
	return &privacy.RespondStrangerMsgRequestResp{Status: status}, nil
}

// CheckStrangerMsgPermission 是私聊发送的唯一权限判断入口。
// 判断顺序：黑名单 > 好友关系 > 接收者策略 > 陌生人请求状态（含限流）。
func (s *privacyServer) CheckStrangerMsgPermission(ctx context.Context, req *privacy.CheckStrangerMsgPermissionReq) (*privacy.CheckStrangerMsgPermissionResp, error) {
	resp := &privacy.CheckStrangerMsgPermissionResp{
		Allowed:     false,
		Policy:      constant.StrangerMsgPolicyRequest,
		MaxMsgCount: constant.StrangerMsgRequestMaxCount,
		Reason:      "ok",
	}
	if req.FromUserID == "" || req.ToUserID == "" || req.FromUserID == req.ToUserID {
		return nil, errs.ErrArgs.WrapMsg("invalid fromUserID/toUserID")
	}

	// 1. 黑名单：任一方拉黑对方都不允许继续私聊。
	inToBlack, inFromBlack, err := s.blackDB.CheckIn(ctx, req.ToUserID, req.FromUserID)
	if err != nil {
		return nil, err
	}
	if inToBlack || inFromBlack {
		resp.IsBlocked = true
		resp.Reason = "blocked"
		return resp, nil
	}

	// 2. 好友关系：双方互为好友时保持原有逻辑，不受策略影响。
	inFromFriends, inToFriends, err := s.friendDB.CheckIn(ctx, req.FromUserID, req.ToUserID)
	if err != nil {
		return nil, err
	}
	if inFromFriends && inToFriends {
		resp.IsFriend = true
		resp.Allowed = true
		resp.Reason = "is_friend"
		return resp, nil
	}

	// 3. 接收者策略（无记录时按“允许请求”处理）。
	policy, err := s.privacyDB.GetPolicy(ctx, req.ToUserID, constant.StrangerMsgPolicyRequest)
	if err != nil {
		return nil, err
	}
	resp.Policy = policy
	switch policy {
	case constant.StrangerMsgPolicyEveryone:
		resp.Allowed = true
		resp.Reason = "everyone"
		return resp, nil
	case constant.StrangerMsgPolicyFriendsOnly:
		resp.Reason = "friends_only"
		return resp, nil
	}

	// 4. “允许陌生人消息请求”：已接受则放行；已拒绝/已屏蔽则拦截；
	//    pending 或首次联系时按额度原子占用一条。
	current, err := s.privacyDB.GetRequest(ctx, req.FromUserID, req.ToUserID)
	if err != nil {
		return nil, err
	}
	if current != nil {
		resp.RequestStatus = current.Status
		resp.MsgCount = current.MsgCount
		switch current.Status {
		case constant.StrangerMsgRequestAccepted:
			resp.Allowed = true
			resp.Reason = "accepted"
			return resp, nil
		case constant.StrangerMsgRequestRejected:
			resp.Reason = "request_rejected"
			return resp, nil
		case constant.StrangerMsgRequestBlocked:
			resp.IsBlocked = true
			resp.Reason = "blocked"
			return resp, nil
		}
	}

	allowed, latest, err := s.privacyDB.TryConsumeRequest(ctx, req.FromUserID, req.ToUserID, constant.StrangerMsgRequestMaxCount)
	if err != nil {
		return nil, err
	}
	if latest != nil {
		resp.RequestStatus = latest.Status
		resp.MsgCount = latest.MsgCount
	}
	if !allowed {
		resp.Reason = "request_pending"
		return resp, nil
	}
	resp.Allowed = true
	resp.Reason = "ok"
	return resp, nil
}
