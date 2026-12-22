package qr

import (
	"fmt"

	"aim/aim-server/internal/qr/handler"
	"aim/aim-server/internal/qr/rpc"

	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/gin-gonic/gin"
)

// Dependencies QR 网关模块依赖：只依赖独立 QR RPC 服务客户端，不直接访问数据库。
type Dependencies struct {
	Client pbqr.QRClient
}

// Module QR 邀请凭证模块的 HTTP 路由集合。
type Module struct {
	handler *handler.Handler
}

func NewModule(deps Dependencies) (*Module, error) {
	if deps.Client == nil {
		return nil, fmt.Errorf("qr: rpc client is required")
	}
	return &Module{handler: handler.New(rpc.NewClient(deps.Client))}, nil
}

// RegisterRoutes 注册 /qr 前缀下的全部路由。
// POST 接口由全局 GinParseToken 解析 token 头；GET /qr/list 由路由中间件补充解析。
func (m *Module) RegisterRoutes(r gin.IRoutes) {
	r.POST("/friend/create", m.handler.CreateFriendInvite)
	r.POST("/friend/refresh", m.handler.RefreshFriendInvite)
	r.POST("/group/create", m.handler.CreateGroupInvite)
	r.POST("/resolve", m.handler.ResolveInvite)
	r.POST("/friend/accept", m.handler.AcceptFriendInvite)
	r.POST("/group/accept", m.handler.AcceptGroupInvite)
	r.POST("/revoke", m.handler.RevokeInvite)
	r.GET("/list", m.handler.GetInviteList)
}
