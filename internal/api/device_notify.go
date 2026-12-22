package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/utils/idutil"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/aim-im/aim-tools/utils/timeutil"

	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/log"

	"aim/aim-server/pkg/auth/service"
	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/model"
)

// deviceNotifier 复用 IM BusinessNotification 把「网页端已登录 / 设备被退出」事件推给同账号设备。
// 与 RTC 事件一样不落会话、不计未读，移动端收到 key=auth.device 后刷新设备列表并提示。
type deviceNotifier struct {
	c       msg.MsgClient
	adminID string
}

func newDeviceNotifier(c msg.MsgClient, adminID string) *deviceNotifier {
	return &deviceNotifier{c: c, adminID: adminID}
}

func (n *deviceNotifier) NotifyDeviceEvent(ctx context.Context, recvUserID string, event model.DeviceEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	detail := jsonutil.StructToJsonString(&struct {
		Key  string `json:"key"`
		Data string `json:"data"`
	}{Key: "auth.device", Data: string(payload)})
	req := &msg.SendMsgReq{MsgData: &sdkws.MsgData{
		SendID:      n.adminID,
		RecvID:      recvUserID,
		Content:     []byte(jsonutil.StructToJsonString(&sdkws.NotificationElem{Detail: detail})),
		MsgFrom:     constant.SysMsgType,
		ContentType: constant.BusinessNotification,
		SessionType: constant.SingleChatType,
		CreateTime:  timeutil.GetCurrentTimestampByMill(),
		ClientMsgID: idutil.GetMsgIDByMD5(fmt.Sprintf("%s:%s", event.EventID, recvUserID)),
		Options: config.GetOptionsByNotification(config.NotificationConfig{
			IsSendMsg:        false,
			ReliabilityLevel: 1,
			UnreadCount:      false,
		}, nil),
	}}
	_, err = n.c.SendMsg(ctx, req)
	return err
}

// attachDeviceNotifier 尝试把设备事件推送器挂到认证服务上；缺少消息服务或管理员账号时仅降级不阻断启动。
func attachDeviceNotifier(ctx context.Context, svc *service.Service, cfg *Config, client discovery.SvcDiscoveryRegistry) {
	if len(cfg.Share.IMAdminUserID) == 0 {
		log.ZWarn(ctx, "device notifier disabled: IMAdminUserID is empty", nil)
		return
	}
	msgConn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Msg)
	if err != nil {
		log.ZWarn(ctx, "device notifier disabled: get msg conn failed", err)
		return
	}
	svc.SetDeviceNotifier(newDeviceNotifier(msg.NewMsgClient(msgConn), cfg.Share.IMAdminUserID[0]))
}

// 编译期断言接口实现。
var _ service.DeviceNotifier = (*deviceNotifier)(nil)
