package cmd

import (
	"context"

	"aim/aim-server/internal/rpc/qr"
	"aim/aim-server/pkg/common/startrpc"
	"aim/aim-server/pkg/common/storage/versionctx"
	"aim/aim-server/version"

	"github.com/aim-im/aim-tools/system/program"
	"github.com/spf13/cobra"
)

type QRRpcCmd struct {
	*RootCmd
	ctx       context.Context
	configMap map[string]any
	qrConfig  *qr.Config
}

func NewQRRpcCmd() *QRRpcCmd {
	var qrConfig qr.Config
	ret := &QRRpcCmd{qrConfig: &qrConfig}
	ret.configMap = map[string]any{
		AimRPCQRCfgFileName:     &qrConfig.RpcConfig,
		RedisConfigFileName:     &qrConfig.RedisConfig,
		PostgresConfigFileName:  &qrConfig.PostgresConfig,
		ShareFileName:           &qrConfig.Share,
		DiscoveryConfigFilename: &qrConfig.Discovery,
	}
	ret.RootCmd = NewRootCmd(program.GetProcessName(), WithConfigMap(ret.configMap))
	ret.ctx = context.WithValue(context.Background(), "version", version.Version)
	ret.Command.RunE = func(cmd *cobra.Command, args []string) error {
		return ret.runE()
	}
	return ret
}

func (q *QRRpcCmd) Exec() error {
	return q.Execute()
}

func (q *QRRpcCmd) runE() error {
	return startrpc.Start(q.ctx, &q.qrConfig.Discovery, &q.qrConfig.RpcConfig.Prometheus, q.qrConfig.RpcConfig.RPC.ListenIP,
		q.qrConfig.RpcConfig.RPC.RegisterIP, q.qrConfig.RpcConfig.RPC.AutoSetPorts, q.qrConfig.RpcConfig.RPC.Ports,
		q.Index(), q.qrConfig.Share.RpcRegisterName.QR, &q.qrConfig.Share, q.qrConfig,
		nil,
		qr.Start, versionctx.EnableVersionCtx())
}
