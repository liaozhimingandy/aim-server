package msg

import (
	"context"

	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// checkStrangerMsgPermission 是私聊消息的陌生人策略闸门。
// 由接收者的隐私设置决定非好友能否发送：仅好友、允许请求（限条数）、所有人。
// 好友之间、管理员/系统消息（MsgFrom=SysMsgType，网关已禁止客户端伪造）不受影响。
func (m *msgServer) checkStrangerMsgPermission(ctx context.Context, msg *sdkws.MsgData) error {
	if msg == nil || msg.SendID == "" || msg.RecvID == "" || msg.SendID == msg.RecvID {
		return nil
	}
	if m.isAdminUserID(msg.SendID) {
		return nil
	}
	// 只有服务端生成的通知才豁免；MsgFrom 由网关强制写成 UserMsgType，
	// 客户端再想用 msgFrom=SysMsgType 跳过策略会被这里拦住并继续走完整校验。
	if isServerGeneratedMsg(msg) && isReservedNotificationContentType(msg.ContentType) {
		return nil
	}
	if m.privacyClient == nil {
		return nil
	}
	resp, err := m.privacyClient.CheckStrangerMsgPermission(ctx, msg.SendID, msg.RecvID)
	if err != nil {
		return err
	}
	if resp.GetAllowed() {
		return nil
	}
	// 记录被拦截的发送方与原因，便于排查“消息发不出去”的客诉。
	log.ZWarn(ctx, "stranger message blocked by receiver policy", nil,
		"sendID", msg.SendID, "recvID", msg.RecvID, "policy", resp.GetPolicy(),
		"requestStatus", resp.GetRequestStatus(), "msgCount", resp.GetMsgCount(),
		"maxMsgCount", resp.GetMaxMsgCount(), "reason", resp.GetReason(),
		"operationID", mcontext.GetOperationID(ctx))

	switch resp.GetReason() {
	case "blocked":
		return servererrs.ErrBlockedByPeer.WrapMsg("receiver has blocked you")
	case "friends_only":
		return servererrs.ErrNotPeersFriend.WrapMsg("receiver only accepts messages from friends")
	case "request_rejected":
		return servererrs.ErrStrangerMsgRejected.WrapMsg("receiver rejected your message request")
	case "request_pending":
		return servererrs.ErrStrangerMsgRequestPending.WrapMsg("message request is pending, wait for the receiver to accept")
	default:
		return errs.ErrNoPermission.WrapMsg("stranger message is not allowed")
	}
}

// isAdminUserID 判断发送者是否为配置里的管理员账号（系统通知的发送方）。
func (m *msgServer) isAdminUserID(userID string) bool {
	for _, id := range m.config.Share.IMAdminUserID {
		if id == userID {
			return true
		}
	}
	return false
}
