package service

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

// SetDeviceNotifier 注入设备登录/退出事件推送器。
func (s *Service) SetDeviceNotifier(n DeviceNotifier) { s.notifier = n }

// notifyDeviceEvent 异步把设备事件推给同账号其它端；推送失败不影响登录/撤销结果，
// 移动端还有设备列表轮询与前台刷新兜底。
func (s *Service) notifyDeviceEvent(userID, action string, d *model.Device) {
	if s.notifier == nil || d == nil || userID == "" {
		return
	}
	now := s.now()
	ev := model.DeviceEvent{
		EventID:    d.DeviceID + ":" + action + ":" + itoa64(now.UnixMilli()),
		Action:     action,
		DeviceID:   d.DeviceID,
		DeviceType: d.DeviceType,
		DeviceName: d.DeviceName,
		Platform:   d.Platform,
		OSVersion:  d.OSVersion,
		AppVersion: d.AppVersion,
		Timestamp:  now.UnixMilli(),
	}
	go func() {
		ctx, cancel := context.WithTimeout(mcontext.NewCtx("device_event_"+ev.EventID), 5*time.Second)
		defer cancel()
		if err := s.notifier.NotifyDeviceEvent(ctx, userID, ev); err != nil {
			log.ZWarn(ctx, "push device event failed", err,
				"userID", userID, "action", action, "deviceID", ev.DeviceID, "deviceType", ev.DeviceType)
		}
	}()
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
