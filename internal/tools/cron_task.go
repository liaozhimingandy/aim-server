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

package tools

import (
	"context"
	"time"

	"aim/aim-server/internal/officialpush"
	"aim/aim-server/pkg/common/config"
	kdisc "aim/aim-server/pkg/common/discoveryregister"
	"aim/aim-server/pkg/common/storage/database/pg"
	oa "aim/aim-server/pkg/officialaccount"
	pbconversation "github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/third"

	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/mw"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"aim/aim-server/internal/push/offlinepush"
	cacheredis "aim/aim-server/pkg/common/storage/cache/redis"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/robfig/cron/v3"
)

type CronTaskConfig struct {
	CronTask       config.CronTask
	Share          config.Share
	Discovery      config.Discovery
	PostgresConfig config.Postgres
	// Redis / Push 供官方账号广播收敛、限流与认证过期任务复用
	Redis config.Redis
	Push  config.Push
	// FcmConfigPath 由 cmd 层注入（推送凭据文件的绝对路径）。
	FcmConfigPath string
}

func Start(ctx context.Context, config *CronTaskConfig) error {
	log.CInfo(ctx, "CRON-TASK server is initializing", "chatRecordsClearTime", config.CronTask.CronExecuteTime, "msgDestructTime", config.CronTask.RetainChatRecords)
	if config.CronTask.RetainChatRecords < 1 {
		return errs.New("msg destruct time must be greater than 1").Wrap()
	}
	client, err := kdisc.NewDiscoveryRegister(&config.Discovery, &config.Share, nil)
	if err != nil {
		return errs.WrapMsg(err, "failed to register discovery service")
	}
	client.AddOption(mw.GrpcClient(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	ctx = mcontext.SetOpUserID(ctx, config.Share.IMAdminUserID[0])

	msgConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Msg)
	if err != nil {
		return err
	}

	thirdConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Third)
	if err != nil {
		return err
	}

	conversationConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Conversation)
	if err != nil {
		return err
	}

	pgdb, err := pg.OpenShared(ctx, config.PostgresConfig)
	if err != nil {
		return errs.WrapMsg(err, "failed to open postgres for cron task")
	}
	srv := &cronServer{
		ctx:                ctx,
		config:             config,
		cron:               cron.New(),
		msgClient:          msg.NewMsgClient(msgConn),
		conversationClient: pbconversation.NewConversationClient(conversationConn),
		thirdClient:        third.NewThirdClient(thirdConn),
		accountStore:       pg.NewAccountStore(pgdb),
		pgdb:               pgdb,
	}
	srv.initOfficialPush(ctx)

	if err := srv.registerClearS3(); err != nil {
		return err
	}
	if err := srv.registerDeleteMsg(); err != nil {
		return err
	}
	if err := srv.registerClearUserMsg(); err != nil {
		return err
	}
	if err := srv.registerExpireUserBans(); err != nil {
		return err
	}
	if err := srv.registerOfficialAccountTasks(); err != nil {
		return err
	}
	log.ZDebug(ctx, "start cron task", "CronExecuteTime", config.CronTask.CronExecuteTime)
	srv.cron.Start()
	<-ctx.Done()
	return nil
}

type cronServer struct {
	ctx                context.Context
	config             *CronTaskConfig
	cron               *cron.Cron
	msgClient          msg.MsgClient
	conversationClient pbconversation.ConversationClient
	thirdClient        third.ThirdClient
	accountStore       *pg.AccountStore
	pgdb               *pg.DB
	oaNotifier         oa.Notifier
	oaLimiter          oa.Limiter
	oaRateLimits       oa.RateLimits
}

// initOfficialPush 构造官方账号广播收敛所需的 Notifier / Limiter。
// 任何一步失败都只降级（记为 nil），不阻塞其它既有 cron 任务。
func (c *cronServer) initOfficialPush(ctx context.Context) {
	c.oaRateLimits = oa.RateLimitsFromEnv()
	if c.config.Redis.Address == nil || len(c.config.Redis.Address) == 0 {
		log.ZWarn(ctx, "official account cron: redis not configured, limiter disabled", nil)
		return
	}
	rdb, err := redisutil.NewRedisClient(ctx, c.config.Redis.Build())
	if err != nil {
		log.ZWarn(ctx, "official account cron: redis unavailable, limiter disabled", err)
		return
	}
	c.oaLimiter = oa.NewRedisLimiter(rdb)
	thirdCache := cacheredis.NewThirdCache(rdb)
	pusher, perr := offlinepush.NewOfflinePusher(&c.config.Push, thirdCache, c.config.FcmConfigPath)
	if perr != nil {
		log.ZWarn(ctx, "official account cron: push unavailable, deliveries stay PENDING", perr)
		return
	}
	c.oaNotifier = officialpush.New(pusher)
}

// registerOfficialAccountTasks 官方账号 P2 的三条持久化调度。
// 注意：cron.New() 用标准 5 段解析（没有 WithSeconds），表达式必须是 5 段，
// 否则 AddFunc 直接返回错误、整个 cron 服务起不来。
//   - 广播投递收敛（每分钟）：把 StartBroadcast 落的 PENDING 台账推出去并回写结果
//   - 定时发布（每分钟）：SCHEDULED 到期且账号/能力/审核三重校验通过才发布
//   - 认证过期（每 5 分钟）：Server 权威判定，到期改状态并掐掉该账号的待执行投递
func (c *cronServer) registerOfficialAccountTasks() error {
	if _, err := c.cron.AddFunc("* * * * *", c.drainOfficialBroadcasts); err != nil {
		return errs.WrapMsg(err, "failed to register official broadcast drain")
	}
	if _, err := c.cron.AddFunc("* * * * *", c.publishOfficialScheduledPosts); err != nil {
		return errs.WrapMsg(err, "failed to register official scheduled publish")
	}
	if _, err := c.cron.AddFunc("*/5 * * * *", c.expireOfficialVerifications); err != nil {
		return errs.WrapMsg(err, "failed to register official verification expiry")
	}
	return nil
}

func (c *cronServer) officialDrainOptions() oa.DrainOptions {
	return oa.DrainOptions{
		Notifier:   c.oaNotifier,
		Limiter:    c.oaLimiter,
		RateLimits: c.oaRateLimits,
	}
}

func (c *cronServer) drainOfficialBroadcasts() {
	ctx, cancel := context.WithTimeout(c.ctx, 60*time.Second)
	defer cancel()
	results, err := oa.DrainPendingBroadcasts(ctx, c.pgdb, c.officialDrainOptions(), 20)
	if err != nil {
		log.ZError(c.ctx, "official broadcast drain failed", err)
		return
	}
	for _, r := range results {
		if r.Delivered+r.Failed+r.Skipped > 0 || r.Status != oa.BroadcastRunning {
			log.ZInfo(c.ctx, "official broadcast drained", "broadcast", r.BroadcastID, "status", r.Status,
				"delivered", r.Delivered, "failed", r.Failed, "skipped", r.Skipped, "pending", r.Pending)
		}
	}
}

func (c *cronServer) publishOfficialScheduledPosts() {
	ctx, cancel := context.WithTimeout(c.ctx, 60*time.Second)
	defer cancel()
	n, err := oa.PublishScheduledPosts(ctx, c.pgdb, 100)
	if err != nil {
		log.ZError(c.ctx, "official scheduled publish failed", err)
		return
	}
	if n > 0 {
		log.ZInfo(c.ctx, "official scheduled posts published", "count", n)
	}
}

func (c *cronServer) expireOfficialVerifications() {
	ctx, cancel := context.WithTimeout(c.ctx, 120*time.Second)
	defer cancel()
	ids, err := oa.ExpireVerifications(ctx, c.pgdb, 200)
	if err != nil {
		log.ZError(c.ctx, "official verification expiry failed", err)
		return
	}
	if len(ids) > 0 {
		log.ZInfo(c.ctx, "official verifications expired", "count", len(ids), "accounts", ids)
	}
}

// registerExpireUserBans 每分钟收敛已到期的临时封禁，写 auto_expire 审计记录。
// 使用 DB FOR UPDATE SKIP LOCKED，多 cron 实例并行安全；到期后即使 cron 尚未执行，
// 统一 Guard 也会把已过 disabled_until 的临时封禁按 normal 处理，但持久化状态由此任务收敛。
func (c *cronServer) registerExpireUserBans() error {
	_, err := c.cron.AddFunc("* * * * *", c.expireUserBans)
	return errs.WrapMsg(err, "failed to register expire user bans cron task")
}

func (c *cronServer) expireUserBans() {
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		restored, err := c.accountStore.ExpireUserBans(ctx, 200, time.Now())
		cancel()
		if err != nil {
			log.ZError(c.ctx, "expire user bans failed", err)
			return
		}
		if len(restored) > 0 {
			log.ZInfo(c.ctx, "temporary user bans expired", "count", len(restored), "userIDs", restored)
		}
		if len(restored) < 200 {
			return
		}
	}
}

func (c *cronServer) registerClearS3() error {
	if len(cleanupPasses(c.config.CronTask)) == 0 {
		log.ZInfo(c.ctx, "disable scheduled cleanup of s3",
			"fileExpireTime", c.config.CronTask.FileExpireTime,
			"deleteObjectType", c.config.CronTask.DeleteObjectType,
			"sdklogExpireTime", c.config.CronTask.SdklogExpireTime,
			"sdklogObjectType", c.config.CronTask.SdklogObjectType)
		return nil
	}
	_, err := c.cron.AddFunc(c.config.CronTask.CronExecuteTime, c.clearS3)
	return errs.WrapMsg(err, "failed to register clear s3 cron task")
}

func (c *cronServer) registerDeleteMsg() error {
	if c.config.CronTask.RetainChatRecords <= 0 {
		log.ZInfo(c.ctx, "disable scheduled cleanup of chat records", "retainChatRecords", c.config.CronTask.RetainChatRecords)
		return nil
	}
	_, err := c.cron.AddFunc(c.config.CronTask.CronExecuteTime, c.deleteMsg)
	return errs.WrapMsg(err, "failed to register delete msg cron task")
}

func (c *cronServer) registerClearUserMsg() error {
	_, err := c.cron.AddFunc(c.config.CronTask.CronExecuteTime, c.clearUserMsg)
	return errs.WrapMsg(err, "failed to register clear user msg cron task")
}

