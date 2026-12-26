package msg

import (
	"context"
	"encoding/json"
	"time"

	"aim/aim-server/pkg/common/storage/model"
	"aim/aim-server/pkg/msgprocessor"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
)

// lifecycleRequest 是客户端在 ex 里声明的「本条消息」销毁要求。
//
// 约定（对应产品定义第 3 条）：
//   - 不传 lifecycle_request：使用会话当前策略；
//   - 传 mode=none：本条按普通消息处理（显式退出临时消息模式）；
//   - 传 view_once=true：本条为一次性查看（仅图片/视频/语音/文件）。
//
// 客户端不能传 expire_at：过期时间只能由服务端按自己的时钟算。
type lifecycleRequest struct {
	Mode            string `json:"mode"`
	DurationSeconds int32  `json:"duration_seconds"`
	ViewOnce        bool   `json:"view_once"`
}

const exLifecycleRequestKey = "lifecycle_request"

// viewOnceSupportedContentType 限定一次性查看支持的消息类型。
// 文本/位置/Sticker 这类「本身就是一次性可读」的内容不提供一次性查看：
// 它们没有可撤销的资源引用，给了选项就是假功能。
func viewOnceSupportedContentType(contentType int32) bool {
	switch contentType {
	case constant.Picture, constant.Video, constant.Voice, constant.File:
		return true
	default:
		return false
	}
}

// prepareEphemeral 在消息投递前生成不可变生命周期快照，写入 msg.Ex。
// 返回 (快照, 被挪进保险箱的原始正文, 错误)。
func (m *msgServer) prepareEphemeral(ctx context.Context, msg *sdkws.MsgData) (*model.LifecycleSnapshot, string, error) {
	if msg == nil || m.EphemeralDB == nil {
		return nil, "", nil
	}
	// 系统通知（撤回提示、删除提示、生命周期提示本身……）不参与销毁策略。
	if msg.MsgFrom == constant.SysMsgType {
		return nil, "", nil
	}
	switch msg.ContentType {
	case constant.MsgRevokeNotification, constant.DeleteMsgsNotification,
		constant.EphemeralLifecycleNotification, constant.EphemeralPolicyNotification:
		return nil, "", nil
	}
	conversationID := msgprocessor.GetConversationIDByMsg(msg)
	if conversationID == "" {
		return nil, "", nil
	}
	policy, err := m.EphemeralDB.GetPolicy(ctx, conversationID)
	if err != nil {
		return nil, "", err
	}

	// 解析客户端声明：ex 是 JSON 对象字符串，其它键（比如引用、at 信息）原样保留。
	existing, exObj := model.ParseLifecycleFromEx(msg.Ex)
	_ = existing
	var req lifecycleRequest
	if raw, ok := exObj[exLifecycleRequestKey]; ok {
		b, _ := json.Marshal(raw)
		if err := json.Unmarshal(b, &req); err != nil {
			return nil, "", errs.ErrArgs.WrapMsg("invalid lifecycle_request")
		}
		delete(exObj, exLifecycleRequestKey)
	}

	mode, duration := policy.Mode, policy.DurationSeconds
	if req.Mode != "" || req.ViewOnce {
		if req.ViewOnce {
			mode, duration = model.LifecycleModeViewOnce, 0
		} else {
			mode, duration, err = model.NormalizePolicy(req.Mode, req.DurationSeconds)
			if err != nil {
				return nil, "", err
			}
		}
	}
	if mode == model.LifecycleModeNone && !req.ViewOnce {
		// 普通消息：把去掉 lifecycle_request 的 ex 写回，避免请求参数落库。
		if len(exObj) > 0 {
			if b, err := json.Marshal(exObj); err == nil {
				msg.Ex = string(b)
			}
		} else {
			msg.Ex = ""
		}
		return nil, "", nil
	}

	if mode == model.LifecycleModeAfterRead && msg.SessionType == constant.ReadGroupChatType {
		return nil, "", errs.ErrArgs.WrapMsg("group chat does not support after_read lifecycle in v1")
	}
	if mode == model.LifecycleModeViewOnce && !viewOnceSupportedContentType(msg.ContentType) {
		return nil, "", errs.ErrArgs.WrapMsg("this content type does not support view_once")
	}

	snap := &model.LifecycleSnapshot{
		Mode:            mode,
		DurationSeconds: duration,
		PolicyVersion:   policy.PolicyVersion,
		ViewOnce:        mode == model.LifecycleModeViewOnce,
		Status:          model.LifecycleStatusActive,
	}
	now := time.UnixMilli(msg.SendTime)
	if now.IsZero() || msg.SendTime <= 0 {
		now = time.Now()
	}
	switch mode {
	case model.LifecycleModeAfterSend:
		snap.ExpireAt = model.ComputeExpireAt(mode, duration, now)
	case model.LifecycleModeAfterRead:
		// 倒计时从「接收方首次真实阅读」开始，发送时没有 expire_at。
		snap.ExpireAt = nil
	}

	newEx, err := model.AttachLifecycleToEx(mustJSON(exObj), snap)
	if err != nil {
		return nil, "", err
	}
	msg.Ex = newEx

	var stashed string
	if snap.ViewOnce {
		// 一次性查看：真实正文进保险箱，消息行里只留占位符。
		// 否则接收方直接从本地数据库或历史同步里就能拿到媒体地址，绕过一次性限制。
		stashed = string(msg.Content)
		msg.Content = []byte(`{"view_once":true,"opened":false}`)
	}
	return snap, stashed, nil
}

func mustJSON(obj map[string]any) string {
	if len(obj) == 0 {
		return ""
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return string(b)
}

// persistEphemeral 在消息成功进入投递链路之后落生命周期记录。
//
// 真正的权威快照已经随 msg.Ex 落进 im_message（与正文同一行、天然一致），
// 这里的 im_message_lifecycle 是可重建的查询索引：
// 即使这里失败，ReconcileLifecycles 也会在 5 分钟内从 ex 补回来。
func (m *msgServer) persistEphemeral(ctx context.Context, msg *sdkws.MsgData, snap *model.LifecycleSnapshot, stashed string) {
	if m.EphemeralDB == nil || snap == nil || msg == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if stashed != "" {
		if err := m.EphemeralDB.StashViewOncePayload(ctx, msg.ServerMsgID, stashed); err != nil {
			log.ZWarn(ctx, "ephemeral stash view_once payload failed", err, "messageID", msg.ServerMsgID)
		}
	}
	rec := &model.LifecycleRecord{
		MessageID:       msg.ServerMsgID,
		ConversationID:  msgprocessor.GetConversationIDByMsg(msg),
		Seq:             msg.Seq,
		Mode:            snap.Mode,
		DurationSeconds: snap.DurationSeconds,
		PolicyVersion:   snap.PolicyVersion,
		ViewOnce:        snap.ViewOnce,
		Status:          model.LifecycleStatusActive,
		ExpireAt:        snap.ExpireAt,
	}
	if err := m.EphemeralDB.CreateLifecycle(ctx, rec); err != nil {
		log.ZWarn(ctx, "ephemeral lifecycle row create failed", err, "messageID", msg.ServerMsgID)
	}
}
