package accountadmin

import (
	"context"
	"errors"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msggateway"
	"github.com/aim-im/aim-tools/discovery"
	"google.golang.org/grpc/metadata"
)

// KickReasonMetadataKey 是 API 传给所有 msggateway 节点的踢线原因元数据。
// 不修改已有 protobuf 字段，保证旧 SDK/旧网关滚动升级兼容。
const KickReasonMetadataKey = "x-aim-kick-reason"

// DiscoveryGatewayKicker 遍历全部 msggateway 实例执行全平台踢线。
type DiscoveryGatewayKicker struct {
	client       discovery.SvcDiscoveryRegistry
	registerName string
}

func NewDiscoveryGatewayKicker(client discovery.SvcDiscoveryRegistry, registerName string) *DiscoveryGatewayKicker {
	return &DiscoveryGatewayKicker{client: client, registerName: registerName}
}

func (k *DiscoveryGatewayKicker) KickAllPlatforms(ctx context.Context, userID, reason string) error {
	if k == nil || k.client == nil || k.registerName == "" {
		return nil
	}
	conns, err := k.client.GetConns(ctx, k.registerName)
	if err != nil {
		return err
	}
	if len(conns) == 0 {
		return errors.New("no msggateway instance available")
	}
	outCtx := ctx
	if reason != "" {
		outCtx = metadata.AppendToOutgoingContext(ctx, KickReasonMetadataKey, reason)
		// 全局 RpcClientInterceptor 会按 RpcCustomHeader 重建 metadata，必须同时写入上下文键。
		outCtx = context.WithValue(outCtx, constant.RpcCustomHeader, []string{KickReasonMetadataKey})
		outCtx = context.WithValue(outCtx, KickReasonMetadataKey, []string{reason})
	}
	var errsOut []error
	for _, conn := range conns {
		// PlatformID=0 是网关约定的「全平台」语义，由 KickUserOffline 展开所有平台连接。
		if _, err := msggateway.NewMsgGatewayClient(conn).KickUserOffline(outCtx, &msggateway.KickUserOfflineReq{
			KickUserIDList: []string{userID},
			PlatformID:     0,
		}); err != nil {
			errsOut = append(errsOut, err)
		}
	}
	return errors.Join(errsOut...)
}
