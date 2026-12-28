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

package msg

import (
	"context"

	"aim/aim-server/pkg/notification"
	"aim/aim-server/pkg/rpcli"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/cache/redis"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/webhook"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/db/redisutil"

	"aim/aim-server/pkg/common/storage/controller"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/rpccache"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-tools/discovery"
	"google.golang.org/grpc"
)

type MessageInterceptorFunc func(ctx context.Context, globalConfig *Config, req *msg.SendMsgReq) (*sdkws.MsgData, error)

// MessageInterceptorChain defines a chain of message interceptor functions.
type MessageInterceptorChain []MessageInterceptorFunc

type Config struct {
	RpcConfig          config.Msg
	RedisConfig        config.Redis
	PostgresConfig     config.Postgres
	KafkaConfig        config.Kafka
	NotificationConfig config.Notification
	Share              config.Share
	WebhooksConfig     config.Webhooks
	LocalCacheConfig   config.LocalCache
	Discovery          config.Discovery
}

// MsgServer encapsulates dependencies required for message handling.
type msgServer struct {
	msg.UnimplementedMsgServer
	RegisterCenter         discovery.SvcDiscoveryRegistry   // Service discovery registry for service registration.
	MsgDatabase            controller.CommonMsgDatabase     // Interface for message database operations.
	UserLocalCache         *rpccache.UserLocalCache         // Local cache for user data.
	FriendLocalCache       *rpccache.FriendLocalCache       // Local cache for friend data.
	GroupLocalCache        *rpccache.GroupLocalCache        // Local cache for group data.
	ConversationLocalCache *rpccache.ConversationLocalCache // Local cache for conversation data.
	Handlers               MessageInterceptorChain          // Chain of handlers for processing messages.
	notificationSender     *notification.NotificationSender // RPC client for sending notifications.
	msgNotificationSender  *MsgNotificationSender           // RPC client for sending msg notifications.
	config                 *Config                          // Global configuration settings.
	// EphemeralDB 是阅后即焚的生命周期存储：发送时写快照、阅读时算 expire_at、到期时清正文。
	EphemeralDB        database.Ephemeral
	webhookClient      *webhook.Client
	conversationClient *rpcli.ConversationClient
	privacyClient      *rpcli.PrivacyClient
	// officialAccounts 判定「官方账号消息传输身份」，用于放行官方账号与用户的私聊。
	officialAccounts *officialIMUserResolver
}

func (m *msgServer) addInterceptorHandler(interceptorFunc ...MessageInterceptorFunc) {
	m.Handlers = append(m.Handlers, interceptorFunc...)

}

func Start(ctx context.Context, config *Config, client discovery.SvcDiscoveryRegistry, server *grpc.Server) error {
	pgdb, err := pg.OpenShared(ctx, config.PostgresConfig)
	if err != nil {
		return err
	}
	rdb, err := redisutil.NewRedisClient(ctx, config.RedisConfig.Build())
	if err != nil {
		return err
	}
	msgDocModel := pg.NewMsg(pgdb)
	msgModel := redis.NewMsgCache(rdb, msgDocModel)
	seqConversation := pg.NewSeqConversation(pgdb)
	idempotency := pg.NewMsgIdempotency(pgdb)
	seqConversationCache := redis.NewSeqConversationCacheRedis(rdb, seqConversation)
	seqUser := pg.NewSeqUser(pgdb)
	seqUserCache := redis.NewSeqUserCacheRedis(rdb, seqUser)
	msgDatabase, err := controller.NewCommonMsgDatabase(msgDocModel, msgModel, seqUserCache, seqConversationCache, idempotency, &config.KafkaConfig)
	if err != nil {
		return err
	}
	userConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.User)
	if err != nil {
		return err
	}
	groupConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Group)
	if err != nil {
		return err
	}
	friendConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Friend)
	if err != nil {
		return err
	}
	conversationConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Conversation)
	if err != nil {
		return err
	}
	conversationClient := rpcli.NewConversationClient(conversationConn)
	s := &msgServer{
		MsgDatabase:            msgDatabase,
		EphemeralDB:            pg.NewEphemeral(pgdb),
		RegisterCenter:         client,
		UserLocalCache:         rpccache.NewUserLocalCache(rpcli.NewUserClient(userConn), &config.LocalCacheConfig, rdb),
		GroupLocalCache:        rpccache.NewGroupLocalCache(rpcli.NewGroupClient(groupConn), &config.LocalCacheConfig, rdb),
		ConversationLocalCache: rpccache.NewConversationLocalCache(conversationClient, &config.LocalCacheConfig, rdb),
		FriendLocalCache:       rpccache.NewFriendLocalCache(rpcli.NewRelationClient(friendConn), &config.LocalCacheConfig, rdb),
		config:                 config,
		webhookClient:          webhook.NewWebhookClient(config.WebhooksConfig.URL),
		conversationClient:     conversationClient,
		privacyClient:          rpcli.NewPrivacyClient(friendConn),
		officialAccounts:       newOfficialIMUserResolver(pgdb),
	}

	s.notificationSender = notification.NewNotificationSender(&config.NotificationConfig, notification.WithLocalSendMsg(s.SendMsg))
	s.msgNotificationSender = NewMsgNotificationSender(config, notification.WithLocalSendMsg(s.SendMsg))

	msg.RegisterMsgServer(server, s)

	return nil
}

func (m *msgServer) conversationAndGetRecvID(conversation *conversation.Conversation, userID string) string {
	if conversation.ConversationType == constant.SingleChatType ||
		conversation.ConversationType == constant.NotificationChatType {
		if userID == conversation.OwnerUserID {
			return conversation.UserID
		} else {
			return conversation.OwnerUserID
		}
	} else if conversation.ConversationType == constant.ReadGroupChatType {
		return conversation.GroupID
	}
	return ""
}
