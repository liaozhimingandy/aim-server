package rpcli

import (
	"context"

	"github.com/aim-im/aim-protocol/privacy"
	"google.golang.org/grpc"
)

// NewPrivacyClient 复用好友服务所在进程的 gRPC 连接，
// 陌生人消息策略与好友/黑名单同库同进程，不额外部署服务。
func NewPrivacyClient(cc grpc.ClientConnInterface) *PrivacyClient {
	return &PrivacyClient{privacy.NewPrivacyClient(cc)}
}

type PrivacyClient struct {
	privacy.PrivacyClient
}

// CheckStrangerMsgPermission 返回私聊发送是否被接收者策略允许。
func (x *PrivacyClient) CheckStrangerMsgPermission(ctx context.Context, fromUserID, toUserID string) (*privacy.CheckStrangerMsgPermissionResp, error) {
	return x.PrivacyClient.CheckStrangerMsgPermission(ctx, &privacy.CheckStrangerMsgPermissionReq{
		FromUserID: fromUserID,
		ToUserID:   toUserID,
	})
}
