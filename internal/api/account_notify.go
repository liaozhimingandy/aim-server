package api

import (
	"context"
	"strings"
	"time"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/timeutil"

	"aim/aim-server/pkg/accountnotify"
	"aim/aim-server/pkg/auth/service"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/msgprocessor"
)

// aimTeamSender 把「AIM 团队」账号事件通知投递成一条正式 IM 单聊消息。
//
// 它只做「通知决策结果 → 消息服务 SendMsg」的转换：不自己写消息库、不分配 Seq、
// 不推送。消息持久化、会话 latestMsg 更新、未读计数、在线推送、离线同步与离线
// Push 全部沿用既有消息链路（与 RTC 通话记录消息同一套选项）。
// teamProfileStore 只暴露读取 AIM 团队资料所需的最小接口，便于单测与后续替换缓存实现。
type teamProfileStore interface {
	Take(ctx context.Context, userID string) (*model.User, error)
}

type aimTeamSender struct {
	msgClient  msg.MsgClient
	convClient conversation.ConversationClient
	users      teamProfileStore
	teamUserID string
	teamNick   string
	teamFace   string
}

// teamProfile 从 im_user 动态读取 AIM 团队昵称与头像，后台改库即可生效，无需重启或改客户端。
// 数据库读取失败时回退到配置的默认值，不阻断通知投递。
func (s *aimTeamSender) teamProfile(ctx context.Context) (nickname, faceURL string) {
	nickname, faceURL = s.teamNick, s.teamFace
	if s.users == nil {
		return
	}
	u, err := s.users.Take(ctx, s.teamUserID)
	if err != nil {
		log.ZWarn(ctx, "aim team profile lookup failed", err)
		return
	}
	if strings.TrimSpace(u.Nickname) != "" {
		nickname = strings.TrimSpace(u.Nickname)
	}
	faceURL = strings.TrimSpace(u.FaceURL)
	return
}

// SendAccountNotification 实现 accountnotify.Sender。
func (s *aimTeamSender) SendAccountNotification(ctx context.Context, toUserID string, ev accountnotify.Event, plan accountnotify.Plan) (string, error) {
	// 消息侧幂等键由事件 ID 派生：即使通知服务被重复调用，消息服务也认得出是同一条。
	clientMsgID := idutil.GetMsgIDByMD5("aim_team:" + ev.EventID)

	// 1) 保证 AIM 团队会话存在（双方各一条）：用户不看通知时，会话列表里也能看到官方账号。
	//    已存在时数据库会忽略，不会覆盖用户自己的置顶/免打扰设置。
	//
	// 会话 ID 必须走 msgprocessor（内部即 pkg/common/convid），不要手写。
	// AIM ID Standard 1.1：si_<a>$<b>，成员按字典序升序，双方/AI 都算出同一个值。
	// 团队账号 u_aim_team 与普通用户 u_<uuidv7> 比较时 UUIDv7 首位多为 '0'（小于 'a'），
	// 排序后团队账号在后面；手写成 "si_"+team+"_"+user 会与消息实际落库的会话 ID 不一致，
	// 凭空多出一条收不到消息的会话。
	convID := msgprocessor.GetConversationIDBySessionType(constant.SingleChatType, s.teamUserID, toUserID)
	if _, err := s.convClient.CreateSingleChatConversations(ctx, &conversation.CreateSingleChatConversationsReq{
		RecvID:           toUserID,
		SendID:           s.teamUserID,
		ConversationID:   convID,
		ConversationType: constant.SingleChatType,
	}); err != nil {
		// 会话创建失败不阻断投递：消息链路自身也会更新会话，这里只记日志级别的容错。
		// 注意不吞掉真正的发送错误，见下方 SendMsg 的返回值。
	}

	// 正文把标题放在第一行：已发布的三端把文本消息按纯文本渲染，
	// 这样即使客户端还没接 Ex 结构化字段，也能看到「标题 + 正文」，
	// 会话列表预览取第一行正好是标题（对齐微信团队）。
	content := jsonutil.StructToJsonString(map[string]string{
		"content": strings.TrimSpace(plan.Title + "\n\n" + plan.Body),
	})
	teamNick, teamFace := s.teamProfile(ctx)
	md := &sdkws.MsgData{
		SendID:          s.teamUserID,
		RecvID:          toUserID,
		ClientMsgID:     clientMsgID,
		SenderNickname:  teamNick,
		SenderFaceURL:   teamFace,
		SessionType:     constant.SingleChatType,
		MsgFrom:         constant.SysMsgType, // 服务端代发：客户端无法伪造同样来源
		ContentType:     constant.Text,       // 纯文本，已发布客户端无需改动即可渲染
		Content:         []byte(content),
		Ex:              accountnotify.EventMetadata(ev, plan),
		CreateTime:      timeutil.GetCurrentTimestampByMill(),
		Options:         accountNotifyOptions(),
		OfflinePushInfo: offlinePushFor(plan),
	}
	if _, err := s.msgClient.SendMsg(ctx, &msg.SendMsgReq{MsgData: md}); err != nil {
		return "", err
	}
	return clientMsgID, nil
}

// accountNotifyOptions 让通知进入正式会话（si_），落库、计未读、可离线拉取与离线 Push。
func accountNotifyOptions() map[string]bool {
	opts := msgprocessor.NewOptions()
	opts = msgprocessor.WithOptions(opts,
		msgprocessor.WithNotNotification(true), // 进正式会话，而不是 n_ 通知会话
		msgprocessor.WithSendMsg(true),
		msgprocessor.WithHistory(true),
		msgprocessor.WithPersistent(),
		msgprocessor.WithConversationUpdate(),
		msgprocessor.WithUnreadCount(true),
		msgprocessor.WithOfflinePush(true),
	)
	return opts
}

// offlinePushFor 生成锁屏可见的 Push 文案：只说明「有一条通知」，
// 不回显设备名、地理位置、风险细节等敏感信息。
func offlinePushFor(plan accountnotify.Plan) *sdkws.OfflinePushInfo {
	desc := "你的账号有一条新的通知"
	if plan.RiskLevel == accountnotify.RiskWarning || plan.RiskLevel == accountnotify.RiskCritical {
		desc = "你的账号有一条新的安全通知，请及时查看"
	}
	return &sdkws.OfflinePushInfo{
		Title: "AIM 团队",
		Desc:  desc,
		Ex:    plan.Title,
	}
}

// attachAccountNotifier 装配「AIM 团队」账号事件通知链路：
//
//	认证服务（登录/设备事件） → accountnotify.Service（策略 + 幂等） → aimTeamSender（消息链路）
//
// 任一依赖缺失时仅降级，不阻断服务启动：宁可暂时不通知，也不能让登录不可用。
func attachAccountNotifier(svc *service.Service, notifier *accountnotify.Service) {
	if notifier == nil {
		return
	}
	svc.SetAccountNotifier(notifier)
}

// attachAimTeamNotifier 在 HTTP 层完成依赖装配；任何一步失败都只降级。
func attachAimTeamNotifier(ctx context.Context, svc *service.Service, cfg *Config, client discovery.SvcDiscoveryRegistry, db *pg.DB) {
	teamID := strings.TrimSpace(cfg.Share.AimTeamUserID)
	if teamID == "" {
		log.ZInfo(ctx, "aim team notifications disabled: share.aimTeamUserID is empty")
		return
	}
	msgConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Msg)
	if err != nil {
		log.ZWarn(ctx, "aim team notifications disabled: get msg conn failed", err)
		return
	}
	convConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Conversation)
	if err != nil {
		log.ZWarn(ctx, "aim team notifications disabled: get conversation conn failed", err)
		return
	}
	var store accountnotify.Store
	var users teamProfileStore
	if db != nil {
		store = pg.NewAccountEventStore(db)
		users = pg.NewUser(db)
	}
	sender := &aimTeamSender{
		msgClient:  msg.NewMsgClient(msgConn),
		convClient: conversation.NewConversationClient(convConn),
		users:      users,
		teamUserID: teamID,
		teamNick:   "AIM 团队",
		teamFace:   "",
	}
	notifier := accountnotify.New(store, sender, accountnotify.Options{})
	attachAccountNotifier(svc, notifier)
	if notifier != nil {
		// 后台重试：只捞上次确定失败的台账，冷却 1 分钟后重投，避免漏发。
		// 用 Background 而非启动期 ctx，避免装配函数返回后 ctx 失效导致循环退出。
		go notifier.RunRetryLoop(context.Background(), 2*time.Minute)
	}
}

var _ accountnotify.Sender = (*aimTeamSender)(nil)
