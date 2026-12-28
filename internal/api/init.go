package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"aim/aim-server/pkg/common/config"
	"github.com/aim-im/aim-tools/mw"
	"github.com/aim-im/aim-tools/utils/datautil"
	"github.com/aim-im/aim-tools/utils/network"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	kdisc "aim/aim-server/pkg/common/discoveryregister"
	"aim/aim-server/pkg/common/prommetrics"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/discovery/etcd"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/system/program"
	"github.com/aim-im/aim-tools/utils/jsonutil"
)

type Config struct {
	API       config.API
	Share     config.Share
	Discovery config.Discovery
	Postgres  config.Postgres
	Redis     config.Redis
	RTC       config.RTC
	// ObjectStorage is the shared RustFS/S3 deployment. Sticker artwork moved out of the binary
	// into this store, so the API needs it to sign client-visible file-domain URLs.
	ObjectStorage config.ObjectStorage
	// Push 是 AIM 既有离线推送配置（aim-push.yml）。官方账号广播只复用它的发送能力做「提醒」，
	// 不走消息链路、不写 IM 消息。
	Push config.Push
	// FcmConfigPath 是 FCM 凭据目录（ConfigPath），仅 fcm 通道需要。
	FcmConfigPath string
}

func Start(ctx context.Context, index int, cfg *Config) error {
	apiPort, err := datautil.GetElemByIndex(cfg.API.Api.Ports, index)
	if err != nil {
		return err
	}

	var client discovery.SvcDiscoveryRegistry

	// Determine whether zk is passed according to whether it is a clustered deployment
	client, err = kdisc.NewDiscoveryRegister(&cfg.Discovery, &cfg.Share, []string{
		cfg.Share.RpcRegisterName.MessageGateway,
	})
	if err != nil {
		return errs.WrapMsg(err, "failed to register discovery service")
	}
	client.AddOption(mw.GrpcClient(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultServiceConfig(fmt.Sprintf(`{"LoadBalancingPolicy": "%s"}`, "round_robin")))

	var (
		netDone        = make(chan struct{}, 1)
		netErr         error
		prometheusPort int
	)

	router, err := newGinRouter(ctx, client, cfg)
	if err != nil {
		return err
	}
	registerIP, err := network.GetRpcRegisterIP("")
	if err != nil {
		return err
	}

	getAutoPort := func() (net.Listener, int, error) {
		registerAddr := net.JoinHostPort(registerIP, "0")
		listener, err := net.Listen("tcp", registerAddr)
		if err != nil {
			return nil, 0, errs.WrapMsg(err, "listen err", "registerAddr", registerAddr)
		}
		_, portStr, _ := net.SplitHostPort(listener.Addr().String())
		port, _ := strconv.Atoi(portStr)
		return listener, port, nil
	}

	if cfg.API.Prometheus.AutoSetPorts && cfg.Discovery.Enable != config.ETCD {
		return errs.New("only etcd support autoSetPorts", "RegisterName", "api").Wrap()
	}

	if cfg.API.Prometheus.Enable {
		var (
			listener net.Listener
		)

		if cfg.API.Prometheus.AutoSetPorts {
			listener, prometheusPort, err = getAutoPort()
			if err != nil {
				return err
			}

			etcdClient, ok := client.(*etcd.SvcDiscoveryRegistryImpl)
			if !ok {
				return errs.New("only etcd support autoSetPorts").Wrap()
			}

			target, err := jsonutil.JsonMarshal(prommetrics.BuildDefaultTarget(registerIP, prometheusPort))
			if err != nil {
				return errs.Wrap(err)
			}
			err = etcdClient.SetWithLease(ctx, prommetrics.BuildDiscoveryKey(prommetrics.APIKeyName, index), target, prommetrics.TTL)
			if err != nil {
				return errs.WrapMsg(err, "etcd put err")
			}
		} else {
			prometheusPort, err = datautil.GetElemByIndex(cfg.API.Prometheus.Ports, index)
			if err != nil {
				return err
			}
			listener, err = net.Listen("tcp", fmt.Sprintf(":%d", prometheusPort))
			if err != nil {
				return errs.WrapMsg(err, "listen err", "addr", fmt.Sprintf(":%d", prometheusPort))
			}
		}

		go func() {
			if err := prommetrics.ApiInit(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				netErr = errs.WrapMsg(err, fmt.Sprintf("api prometheus start err: %d", prometheusPort))
				netDone <- struct{}{}
			}
		}()

	}
	address := net.JoinHostPort(network.GetListenIP(cfg.API.Api.ListenIP), strconv.Itoa(apiPort))

	server := http.Server{Addr: address, Handler: router}
	log.CInfo(ctx, "API server is initializing", "address", address, "apiPort", apiPort, "prometheusPort", prometheusPort)
	go func() {
		err = server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			netErr = errs.WrapMsg(err, fmt.Sprintf("api start err: %s", server.Addr))
			netDone <- struct{}{}

		}
	}()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	select {
	case <-sigs:
		program.SIGTERMExit()
		err := server.Shutdown(ctx)
		if err != nil {
			return errs.WrapMsg(err, "shutdown err")
		}
	case <-netDone:
		close(netDone)
		return netErr
	}
	return nil
}
