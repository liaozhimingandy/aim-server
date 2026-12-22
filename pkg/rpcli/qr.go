package rpcli

import (
	"github.com/aim-im/aim-protocol/qr"
	"google.golang.org/grpc"
)

func NewQRClient(cc grpc.ClientConnInterface) qr.QRClient {
	return qr.NewQRClient(cc)
}
