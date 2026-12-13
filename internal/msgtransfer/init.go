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

package msgtransfer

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

	"github.com/aim-im/aim-tools/discovery/etcd"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/network"

	"github.com/aim-im/aim-server/v3/pkg/common/prommetrics"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/cache/redis"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/database/pg"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/utils/datautil"

	conf "github.com/aim-im/aim-server/v3/pkg/common/config"
	discRegister "github.com/aim-im/aim-server/v3/pkg/common/discoveryregister"
	kdisc "github.com/aim-im/aim-server/v3/pkg/common/discoveryregister"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/controller"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mw"
	"github.com/aim-im/aim-tools/system/program"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type MsgTransfer struct {
	// This consumer aggregated messages, subscribed to the topic:toRedis,
	//  the message is stored in redis, Incr Redis, and then the message is sent to toPush topic for push,
	// and the message is sent to toMongo topic for persistence
	historyCH *OnlineHistoryRedisConsumerHandler
	//This consumer handle message to pg
	historyPGCH *OnlineHistoryPGConsumerHandler
	ctx         context.Context
	cancel      context.CancelFunc
}

type Config struct {
	MsgTransfer    conf.MsgTransfer
	RedisConfig    conf.Redis
	PostgresConfig conf.Postgres
	KafkaConfig    conf.Kafka
	Share          conf.Share
	WebhooksConfig conf.Webhooks
	Discovery      conf.Discovery
}

func Start(ctx context.Context, index int, config *Config) error {

	log.CInfo(ctx, "MSG-TRANSFER server is initializing", "prometheusPorts",
		config.MsgTransfer.Prometheus.Ports, "index", index)

	pgdb, err := pg.OpenShared(ctx, config.PostgresConfig)
	if err != nil {
		return err
	}
	rdb, err := redisutil.NewRedisClient(ctx, config.RedisConfig.Build())
	if err != nil {
		return err
	}
	client, err := discRegister.NewDiscoveryRegister(&config.Discovery, &config.Share, nil)
	if err != nil {
		return err
	}
	client.AddOption(mw.GrpcClient(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultServiceConfig(fmt.Sprintf(`{"LoadBalancingPolicy": "%s"}`, "round_robin")))

	msgDocModel := pg.NewMsg(pgdb)
	msgModel := redis.NewMsgCache(rdb, msgDocModel)
	seqConversation := pg.NewSeqConversation(pgdb)
	idempotency := pg.NewMsgIdempotency(pgdb)
	seqConversationCache := redis.NewSeqConversationCacheRedis(rdb, seqConversation)
	seqUser := pg.NewSeqUser(pgdb)
	seqUserCache := redis.NewSeqUserCacheRedis(rdb, seqUser)
	msgTransferDatabase, err := controller.NewMsgTransferDatabase(msgDocModel, msgModel, seqUserCache, seqConversationCache, idempotency, &config.KafkaConfig)
	if err != nil {
		return err
	}
	historyCH, err := NewOnlineHistoryRedisConsumerHandler(ctx, client, config, msgTransferDatabase)
	if err != nil {
		return err
	}
	historyPGCH, err := NewOnlineHistoryPGConsumerHandler(&config.KafkaConfig, msgTransferDatabase)
	if err != nil {
		return err
	}

	msgTransfer := &MsgTransfer{
		historyCH:   historyCH,
		historyPGCH: historyPGCH,
	}
	return msgTransfer.Start(index, config)
}

func (m *MsgTransfer) Start(index int, cfg *Config) error {
	m.ctx, m.cancel = context.WithCancel(context.Background())
	var (
		netDone = make(chan struct{}, 1)
		netErr  error
	)

	go m.historyCH.historyConsumerGroup.RegisterHandleAndConsumer(m.ctx, m.historyCH)
	go m.historyPGCH.historyConsumerGroup.RegisterHandleAndConsumer(m.ctx, m.historyPGCH)
	go m.historyCH.HandleUserHasReadSeqMessages(m.ctx)

	client, err := kdisc.NewDiscoveryRegister(&cfg.Discovery, &cfg.Share, nil)
	if err != nil {
		return errs.WrapMsg(err, "failed to register discovery service")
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

	if cfg.MsgTransfer.Prometheus.AutoSetPorts && cfg.Discovery.Enable != conf.ETCD {
		return errs.New("only etcd support autoSetPorts", "RegisterName", "api").Wrap()
	}

	if cfg.MsgTransfer.Prometheus.Enable {
		var (
			listener       net.Listener
			prometheusPort int
		)

		if cfg.MsgTransfer.Prometheus.AutoSetPorts {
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
			err = etcdClient.SetWithLease(context.TODO(), prommetrics.BuildDiscoveryKey(prommetrics.MessageTransferKeyName, index), target, prommetrics.TTL)
			if err != nil {
				return errs.WrapMsg(err, "etcd put err")
			}
		} else {
			prometheusPort, err = datautil.GetElemByIndex(cfg.MsgTransfer.Prometheus.Ports, index)
			if err != nil {
				return err
			}
			listener, err = net.Listen("tcp", fmt.Sprintf(":%d", prometheusPort))
			if err != nil {
				return errs.WrapMsg(err, "listen err", "addr", fmt.Sprintf(":%d", prometheusPort))
			}
		}

		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.ZPanic(m.ctx, "MsgTransfer Start Panic", errs.ErrPanic(r))
				}
			}()
			if err := prommetrics.TransferInit(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				netErr = errs.WrapMsg(err, "prometheus start error", "prometheusPort", prometheusPort)
				netDone <- struct{}{}
			}
		}()
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)
	select {
	case <-sigs:
		program.SIGTERMExit()
		// graceful close kafka client.
		m.cancel()
		m.historyCH.Close()
		m.historyCH.historyConsumerGroup.Close()
		m.historyPGCH.historyConsumerGroup.Close()
		return nil
	case <-netDone:
		m.cancel()
		m.historyCH.Close()
		m.historyCH.historyConsumerGroup.Close()
		m.historyPGCH.historyConsumerGroup.Close()
		close(netDone)
		return netErr
	}
}
