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

package api

import (
	"github.com/gin-gonic/gin"

	"github.com/aim-im/aim-protocol/privacy"
	"github.com/aim-im/aim-tools/a2r"
	"github.com/aim-im/aim-tools/mcontext"
)

// PrivacyApi 暴露陌生人消息策略与陌生人消息请求的 HTTP 入口。
// 所有请求的用户身份都取自 token，忽略客户端传入的 userID，避免越权改别人的设置。
type PrivacyApi struct {
	Client privacy.PrivacyClient
}

func NewPrivacyApi(client privacy.PrivacyClient) PrivacyApi {
	return PrivacyApi{client}
}

func (p *PrivacyApi) GetStrangerMsgPolicy(c *gin.Context) {
	a2r.Call(c, privacy.PrivacyClient.GetStrangerMsgPolicy, p.Client, &a2r.Option[privacy.GetStrangerMsgPolicyReq, privacy.GetStrangerMsgPolicyResp]{
		BindAfter: func(req *privacy.GetStrangerMsgPolicyReq) error {
			req.UserID = mcontext.GetOpUserID(c)
			return nil
		},
	})
}

func (p *PrivacyApi) SetStrangerMsgPolicy(c *gin.Context) {
	a2r.Call(c, privacy.PrivacyClient.SetStrangerMsgPolicy, p.Client, &a2r.Option[privacy.SetStrangerMsgPolicyReq, privacy.SetStrangerMsgPolicyResp]{
		BindAfter: func(req *privacy.SetStrangerMsgPolicyReq) error {
			req.UserID = mcontext.GetOpUserID(c)
			return nil
		},
	})
}

func (p *PrivacyApi) GetStrangerMsgRequests(c *gin.Context) {
	a2r.Call(c, privacy.PrivacyClient.GetStrangerMsgRequests, p.Client, &a2r.Option[privacy.GetStrangerMsgRequestsReq, privacy.GetStrangerMsgRequestsResp]{
		BindAfter: func(req *privacy.GetStrangerMsgRequestsReq) error {
			req.UserID = mcontext.GetOpUserID(c)
			return nil
		},
	})
}

func (p *PrivacyApi) RespondStrangerMsgRequest(c *gin.Context) {
	a2r.Call(c, privacy.PrivacyClient.RespondStrangerMsgRequest, p.Client, &a2r.Option[privacy.RespondStrangerMsgRequestReq, privacy.RespondStrangerMsgRequestResp]{
		BindAfter: func(req *privacy.RespondStrangerMsgRequestReq) error {
			req.ToUserID = mcontext.GetOpUserID(c)
			return nil
		},
	})
}
