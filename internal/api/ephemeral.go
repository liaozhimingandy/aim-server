package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"aim/aim-server/pkg/common/convid"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/rpcli"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/utils/datautil"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/gin-gonic/gin"
)

// EphemeralApi 是「阅后即焚 / 消息自动销毁」的 HTTP 入口。
//
// 为什么放在 HTTP 层而不是新增 gRPC 方法：AIM 的 RPC 契约由
// third_party/aim-protocol 的 .proto 生成，本轮不允许为了一个功能重生成整套 pb，
// 因此生命周期相关的「策略读写 / 阅读上报 / 状态查询 / 一次性打开」都走 HTTP，
// 而消息本身的生命周期快照随 ex 一起走既有消息链路，不新增 ContentType、不改 proto。
type EphemeralApi struct {
	Client             msg.MsgClient
	conversationClient *rpcli.ConversationClient
	store              database.Ephemeral
}

func NewEphemeralApi(client msg.MsgClient, conversationClient *rpcli.ConversationClient,
	store database.Ephemeral) EphemeralApi {
	return EphemeralApi{Client: client, conversationClient: conversationClient, store: store}
}

// ephemeralTips 是生命周期事件通知的 Detail 结构（复用 NotificationElem 外壳）。
type ephemeralTips struct {
	Type            string   `json:"type"`
	ConversationID  string   `json:"conversation_id"`
	MessageIDs      []string `json:"message_ids,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	DurationSeconds int32    `json:"duration_seconds,omitempty"`
	PolicyVersion   int32    `json:"policy_version,omitempty"`
	ReaderUserID    string   `json:"reader_user_id,omitempty"`
	OperatorUserID  string   `json:"operator_user_id,omitempty"`
	ExpireAt        int64    `json:"expire_at,omitempty"`
	Status          string   `json:"status,omitempty"`
	EventTime       int64    `json:"event_time"`
}

// ---------- 请求体 ----------

type ephemeralPolicySetReq struct {
	ConversationID  string `json:"conversation_id"`
	Mode            string `json:"mode"`
	DurationSeconds int32  `json:"duration_seconds"`
}

type ephemeralConversationReq struct {
	ConversationID string `json:"conversation_id"`
}

type ephemeralMessagesReq struct {
	ConversationID string   `json:"conversation_id"`
	MessageIDs     []string `json:"message_ids"`
}

type ephemeralViewOnceReq struct {
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
}

// ---------- 辅助 ----------

func ephemeralCaller(c *gin.Context) string {
	return mcontext.GetOpUserID(c)
}

// ephemeralSessionType 从会话 ID 前缀判断单聊/群聊，与 msg 层 fillSearchConversation 的约定一致。
func ephemeralSessionType(conversationID string) int32 {
	if convid.IsGroup(conversationID) {
		return constant.ReadGroupChatType
	}
	return constant.SingleChatType
}

// ephemeralSingleChatUsers 从 si_<a>.<b> 里取出两个用户 ID。
//
// AIM ID Standard 1.1：成员之间用 "$" 分隔，user_id 不会含 "$"，所以这里是
// 无歧义切分。（1.0 用 "_" 拼接，与 user_id 的 "u_" 前缀撞车，曾导致单聊生命周期
// 通知被发给 "u" 和 "<hex9>_u_<hex9>" 两个不存在的收件人。）
func ephemeralSingleChatUsers(conversationID string) []string {
	a, b, ok := convid.SplitSingle(conversationID)
	if !ok {
		return nil
	}
	return []string{a, b}
}

// broadcastLifecycleEvent 用统一的瞬态通知把生命周期事件推给会话里所有在线设备。
// 通知带 history=false / unreadCount=false / offlinePush=false / sendMsg=false，
// 不进未读、不补离线推送，与撤回通知（MsgRevokeNotification）走同一套机制。
//
// SER-05：这里必须 sendMsg=false。msgtransfer 的 categorizeMessageLists 只有在
// options.IsSendMsg() 为真时才把消息放进 storageMsgList，一旦为真就会给它分配
// conversation_seq 并写 im_message——瞬态生命周期事件会凭空消耗会话序列号、
// 污染历史分页与 seq 游标，接收端还会把它当一条"真实消息"入库。
// 置为 false 后它只会进 notStorageNotificationList，直接走 push topic 投递。
func (e *EphemeralApi) broadcastLifecycleEvent(ctx context.Context, conversationID string, contentType int32, tips *ephemeralTips) {
	if e.Client == nil {
		return
	}
	sendCtx := context.WithoutCancel(ctx)
	detail, err := json.Marshal(tips)
	if err != nil {
		log.ZWarn(sendCtx, "ephemeral tips marshal failed", err)
		return
	}
	content, err := json.Marshal(&sdkws.NotificationElem{Detail: string(detail)})
	if err != nil {
		log.ZWarn(sendCtx, "ephemeral notification elem marshal failed", err)
		return
	}
	send := func(recvID, groupID string, sessionType int32) {
		options := make(map[string]bool, 8)
		datautil.SetSwitchFromOptions(options, constant.IsHistory, false)
		datautil.SetSwitchFromOptions(options, constant.IsPersistent, false)
		datautil.SetSwitchFromOptions(options, constant.IsOfflinePush, false)
		datautil.SetSwitchFromOptions(options, constant.IsUnreadCount, false)
		datautil.SetSwitchFromOptions(options, constant.IsConversationUpdate, false)
		datautil.SetSwitchFromOptions(options, constant.IsSendMsg, false)
		md := &sdkws.MsgData{
			SendID:      "ephemeral",
			RecvID:      recvID,
			GroupID:     groupID,
			ClientMsgID: idutil.GetMsgIDByMD5("ephemeral" + conversationID + tips.Type),
			MsgFrom:     constant.SysMsgType,
			ContentType: contentType,
			SessionType: sessionType,
			Content:     content,
			Options:     options,
			CreateTime:  time.Now().UnixMilli(),
		}
		if _, err := e.Client.SendMsg(sendCtx, &msg.SendMsgReq{MsgData: md}); err != nil {
			log.ZWarn(sendCtx, "ephemeral notification send failed", err, "conversationID", conversationID)
		}
	}
	if ephemeralSessionType(conversationID) == constant.ReadGroupChatType {
		send("", convid.GroupIDOf(conversationID), constant.ReadGroupChatType)
		return
	}
	for _, userID := range ephemeralSingleChatUsers(conversationID) {
		send(userID, "", constant.SingleChatType)
	}
}

func (e *EphemeralApi) requireMember(c *gin.Context, conversationID string) (string, bool) {
	caller := ephemeralCaller(c)
	if caller == "" {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("missing caller"))
		return "", false
	}
	if conversationID == "" {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("conversation_id is required"))
		return "", false
	}
	if e.conversationClient != nil {
		conv, err := e.conversationClient.GetConversation(c, conversationID, caller)
		if err != nil || conv == nil || conv.ConversationID == "" {
			apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("caller is not a member of the conversation"))
			return "", false
		}
	}
	return caller, true
}

// ---------- 会话策略 ----------

// GetPolicy POST /msg/ephemeral/get_policy
func (e *EphemeralApi) GetPolicy(c *gin.Context) {
	var req ephemeralConversationReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	if _, ok := e.requireMember(c, req.ConversationID); !ok {
		return
	}
	policy, err := e.store.GetPolicy(c, req.ConversationID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, gin.H{"policy": policy, "server_time": time.Now().UnixMilli()})
}

// SetPolicy POST /msg/ephemeral/set_policy
//
// 只影响之后发送的新消息：策略版本单调递增，已经发送的消息沿用发送时的快照。
func (e *EphemeralApi) SetPolicy(c *gin.Context) {
	var req ephemeralPolicySetReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	caller, ok := e.requireMember(c, req.ConversationID)
	if !ok {
		return
	}
	mode, duration, err := model.NormalizePolicy(req.Mode, req.DurationSeconds)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	// 群聊第一版只允许「发送后统一销毁」和「关闭」，避免逐成员计时在设置页混淆。
	if ephemeralSessionType(req.ConversationID) == constant.ReadGroupChatType && mode == model.LifecycleModeAfterRead {
		mode, duration, err = model.NormalizePolicy(model.LifecycleModeAfterSend, req.DurationSeconds)
		if err != nil {
			apiresp.GinError(c, errs.ErrArgs.WrapMsg("group only supports after_send duration"))
			return
		}
	}
	policy, err := e.store.SetPolicy(c, req.ConversationID, mode, duration, caller)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	e.broadcastLifecycleEvent(c, req.ConversationID, constant.EphemeralPolicyNotification, &ephemeralTips{
		Type:            "policy_updated",
		ConversationID:  req.ConversationID,
		Mode:            policy.Mode,
		DurationSeconds: policy.DurationSeconds,
		PolicyVersion:   policy.PolicyVersion,
		OperatorUserID:  caller,
		EventTime:       time.Now().UnixMilli(),
	})
	apiresp.GinSuccess(c, gin.H{"policy": policy, "server_time": time.Now().UnixMilli()})
}

// ---------- 阅读上报 ----------

// MarkRead POST /msg/ephemeral/read
//
// 只有用户在聊天页真实看到消息时客户端才会上报；分页拉历史、后台预加载都不上报。
// 服务端用两次幂等写（单聊 update where read_at is null / 群聊 receipt 主键）保证
// 「首次阅读」只有一个设备能赢，其它设备拿到同一个 expire_at。
func (e *EphemeralApi) MarkRead(c *gin.Context) {
	var req ephemeralMessagesReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	caller, ok := e.requireMember(c, req.ConversationID)
	if !ok {
		return
	}
	if len(req.MessageIDs) == 0 {
		apiresp.GinSuccess(c, gin.H{"lifecycles": map[string]any{}, "server_time": time.Now().UnixMilli()})
		return
	}
	records, err := e.store.GetLifecycleByMessageIDs(c, req.MessageIDs)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	now := time.Now().UTC()
	sessionType := ephemeralSessionType(req.ConversationID)
	out := make(map[string]*model.LifecycleSnapshot, len(records))
	var started []string
	for _, messageID := range req.MessageIDs {
		rec := records[messageID]
		// 越权保护：只接受属于本会话的消息，否则可以拿别的会话的 message_id 探测生命周期状态。
		if rec != nil && rec.ConversationID != req.ConversationID {
			continue
		}
		if rec == nil || rec.Mode != model.LifecycleModeAfterRead || rec.Status != model.LifecycleStatusActive {
			if rec != nil {
				out[messageID] = rec.Snapshot()
			}
			continue
		}
		if rec.ReadAt == nil && sessionType == constant.SingleChatType {
			expire := now.Add(time.Duration(rec.DurationSeconds) * time.Second)
			updated, first, err := e.store.MarkReadSingle(c, messageID, now, expire)
			if err != nil {
				apiresp.GinError(c, err)
				return
			}
			if updated != nil {
				out[messageID] = updated.Snapshot()
			}
			if first && updated != nil && updated.ExpireAt != nil {
				started = append(started, messageID)
			}
			continue
		}
		if sessionType == constant.ReadGroupChatType {
			expire := now.Add(time.Duration(rec.DurationSeconds) * time.Second)
			first, err := e.store.MarkReadReceipt(c, messageID, req.ConversationID, caller, now, expire)
			if err != nil {
				apiresp.GinError(c, err)
				return
			}
			snap := rec.Snapshot()
			if first {
				snap.ReadAt = &now
				snap.ExpireAt = &expire
				started = append(started, messageID)
			}
			out[messageID] = snap
		}
	}
	for _, messageID := range started {
		snap := out[messageID]
		if snap == nil || snap.ExpireAt == nil {
			continue
		}
		e.broadcastLifecycleEvent(c, req.ConversationID, constant.EphemeralLifecycleNotification, &ephemeralTips{
			Type:           "read_started",
			ConversationID: req.ConversationID,
			MessageIDs:     []string{messageID},
			ReaderUserID:   caller,
			ExpireAt:       snap.ExpireAt.UnixMilli(),
			Status:         snap.Status,
			EventTime:      time.Now().UnixMilli(),
		})
	}
	apiresp.GinSuccess(c, gin.H{"lifecycles": out, "server_time": time.Now().UnixMilli()})
}

// GetStatus POST /msg/ephemeral/get_status
//
// 客户端重连、冷启动、多设备同步时用这个接口对齐生命周期状态，
// 不靠本地计时器推断（本地只负责把 expire_at 画成倒计时）。
func (e *EphemeralApi) GetStatus(c *gin.Context) {
	var req ephemeralMessagesReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	if _, ok := e.requireMember(c, req.ConversationID); !ok {
		return
	}
	records, err := e.store.GetLifecycleByMessageIDs(c, req.MessageIDs)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	out := make(map[string]*model.LifecycleSnapshot, len(records))
	for messageID, rec := range records {
		// 同样的越权保护：跨会话的 message_id 一律不返回。
		if rec.ConversationID != req.ConversationID {
			continue
		}
		out[messageID] = rec.Snapshot()
	}
	apiresp.GinSuccess(c, gin.H{"lifecycles": out, "server_time": time.Now().UnixMilli()})
}

// ---------- 一次性查看 ----------

// OpenViewOnce POST /msg/ephemeral/open_view_once
//
// 一次性查看的授权完全由服务端决定：
//   - 消息行里的 content 只有占位符，真实正文存在 im_view_once_payload 保险箱里；
//   - 同一接收者只能成功取回一次，第二次开始返回 403；
//   - 发送方本人不消耗一次性额度（否则自己发的图自己看不了）。
func (e *EphemeralApi) OpenViewOnce(c *gin.Context) {
	var req ephemeralViewOnceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	caller, ok := e.requireMember(c, req.ConversationID)
	if !ok {
		return
	}
	if req.MessageID == "" {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("message_id is required"))
		return
	}
	rec, err := e.store.GetLifecycle(c, req.MessageID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if rec == nil || !rec.ViewOnce {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("message is not a view-once message"))
		return
	}
	if rec.Status != model.LifecycleStatusActive {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("message has expired"))
		return
	}
	payload, err := e.store.LoadViewOncePayload(c, req.MessageID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if payload == "" {
		apiresp.GinError(c, errs.ErrRecordNotFound.WrapMsg("view-once payload is gone"))
		return
	}
	// 越权校验：消息必须属于请求里的会话，否则「任意会话成员 + 任意 message_id」就能拿到别人的媒体。
	senderID, conversationID, err := e.store.GetMessageSender(c, req.MessageID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if senderID == "" || conversationID != req.ConversationID {
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("message does not belong to this conversation"))
		return
	}
	now := time.Now().UTC()
	// 发送方本人不消耗一次性额度：否则自己发的图自己只能看一次，属于明显缺陷。
	if caller == senderID {
		apiresp.GinSuccess(c, gin.H{
			"content":     json.RawMessage(payload),
			"opened_at":   now.UnixMilli(),
			"expires_at":  now.Add(time.Minute).UnixMilli(),
			"sender_view": true,
			"server_time": now.UnixMilli(),
		})
		return
	}
	view, first, err := e.store.OpenViewOnce(c, req.MessageID, req.ConversationID, caller, now, 60*time.Second)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if !first {
		e.broadcastLifecycleEvent(c, req.ConversationID, constant.EphemeralLifecycleNotification, &ephemeralTips{
			Type:           "view_once_rejected",
			ConversationID: req.ConversationID,
			MessageIDs:     []string{req.MessageID},
			ReaderUserID:   caller,
			Status:         rec.Status,
			EventTime:      time.Now().UnixMilli(),
		})
		apiresp.GinError(c, errs.ErrNoPermission.WrapMsg("view-once media has already been opened"))
		return
	}
	e.broadcastLifecycleEvent(c, req.ConversationID, constant.EphemeralLifecycleNotification, &ephemeralTips{
		Type:           "view_once_opened",
		ConversationID: req.ConversationID,
		MessageIDs:     []string{req.MessageID},
		ReaderUserID:   caller,
		ExpireAt:       view.ExpiresAt.UnixMilli(),
		Status:         rec.Status,
		EventTime:      time.Now().UnixMilli(),
	})
	apiresp.GinSuccess(c, gin.H{
		"content":     json.RawMessage(payload),
		"opened_at":   view.OpenedAt.UnixMilli(),
		"expires_at":  view.ExpiresAt.UnixMilli(),
		"server_time": time.Now().UnixMilli(),
	})
}

// ViewOnceStatus POST /msg/ephemeral/view_once_status
//
// 发送方和接收方都靠它展示「已打开 / 未打开」。
func (e *EphemeralApi) ViewOnceStatus(c *gin.Context) {
	var req ephemeralViewOnceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, errs.ErrArgs.WrapMsg("invalid body: "+err.Error()))
		return
	}
	if _, ok := e.requireMember(c, req.ConversationID); !ok {
		return
	}
	views, err := e.store.GetViewOnce(c, req.MessageID)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if views == nil {
		views = []*database.ViewOnceRecord{}
	}
	apiresp.GinSuccess(c, gin.H{"views": views, "server_time": time.Now().UnixMilli()})
}

// ---------- 到期执行 ----------

// StartExpiryWorker 启动过期扫描。
//
// 设计约束（对应需求第十六条）：
//   - 不为每条消息建 timer：全部消息共用一个批量扫描循环；
//   - 不做全表扫描：只走 im_message_lifecycle_due_idx 部分索引；
//   - 多实例并发安全：领取用 for update skip locked，同一条消息只会被一个实例处理；
//   - 幂等：MarkPurged 与 PurgeMessageContent 都是覆盖式写，重复执行不会有副作用。
func (e *EphemeralApi) StartExpiryWorker(ctx context.Context) {
	interval := 5 * time.Second
	if raw := strings.TrimSpace(os.Getenv("AIM_EPHEMERAL_SWEEP_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= time.Second {
			interval = d
		}
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		reconcileTicker := time.NewTicker(5 * time.Minute)
		defer reconcileTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.sweepOnce(ctx)
			case <-reconcileTicker.C:
				if n, err := e.store.ReconcileLifecycles(ctx, time.Now().Add(-24*time.Hour), 500); err != nil {
					log.ZWarn(ctx, "ephemeral reconcile failed", err)
				} else if n > 0 {
					log.ZInfo(ctx, "ephemeral reconcile filled lifecycle rows", "count", n)
				}
			}
		}
	}()
}

func (e *EphemeralApi) sweepOnce(ctx context.Context) {
	now := time.Now().UTC()
	// 1. 倒计时类（after_send / 单聊 after_read）
	due, err := e.store.ClaimDueLifecycles(ctx, 200, now)
	if err != nil {
		log.ZWarn(ctx, "ephemeral claim due failed", err)
		return
	}
	// 2. 群聊逐成员计时：全员到期才整体清除
	groupDue, err := e.store.ClaimDueGroupReceipts(ctx, 200, now)
	if err != nil {
		log.ZWarn(ctx, "ephemeral claim group receipts failed", err)
	}
	due = append(due, groupDue...)
	if len(due) == 0 {
		return
	}
	byConversation := make(map[string][]string)
	for _, rec := range due {
		if err := e.store.PurgeMessageContent(ctx, rec.MessageID, now); err != nil {
			log.ZWarn(ctx, "ephemeral purge content failed", err, "messageID", rec.MessageID)
			continue
		}
		if err := e.store.MarkPurged(ctx, rec.MessageID, now); err != nil {
			log.ZWarn(ctx, "ephemeral mark purged failed", err, "messageID", rec.MessageID)
			continue
		}
		byConversation[rec.ConversationID] = append(byConversation[rec.ConversationID], rec.MessageID)
	}
	for conversationID, messageIDs := range byConversation {
		e.broadcastLifecycleEvent(ctx, conversationID, constant.EphemeralLifecycleNotification, &ephemeralTips{
			Type:           "message_expired",
			ConversationID: conversationID,
			MessageIDs:     messageIDs,
			Status:         model.LifecycleStatusPurged,
			EventTime:      now.UnixMilli(),
		})
	}
	log.ZInfo(ctx, "ephemeral sweep done", "expired", len(due), "purged", len(byConversation))
}
