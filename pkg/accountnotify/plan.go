package accountnotify

import (
	"fmt"
	"strings"
)

// Action 是通知消息里安全入口的枚举。
// 客户端只认这几个值，并把它们映射到真实页面；未知值一律不展示按钮，
// 避免出现「点了没反应」的假入口。
type Action string

const (
	ActionNone             Action = ""
	ActionAccountSecurity  Action = "account.security"
	ActionAccountDevices   Action = "account.devices"
	ActionAccountStatus    Action = "account.status"
	ActionContactSupport   Action = "support.contact"
)

// Plan 是一条待投递通知的最终内容（服务端唯一来源）。
type Plan struct {
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	RiskLevel RiskLevel `json:"risk_level"`
	Action    Action    `json:"action,omitempty"`
}

// ShouldNotify 表示该事件类型是否进入 IM 通知。
//
// 这里显式列出「不发」的类型（例如常规登录、Token 刷新、WebSocket 重连），
// 而不是反过来靠默认放行，避免上游新增事件时无意中造成通知轰炸。
func ShouldNotify(t EventType) bool {
	switch t {
	case EventRegistered,
		EventFirstLogin,
		EventLogin,
		EventNewDeviceLogin,
		EventSuspiciousLogin,
		EventPasswordChanged,
		EventPasswordReset,
		EventMFAEnabled,
		EventMFADisabled,
		EventDeviceRevoked,
		EventDisabled,
		EventRestored,
		EventSecurityChanged:
		return true
	default:
		return false
	}
}

// BuildPlan 把事件渲染成用户可见的标题与正文。
//
// 文案原则（对齐「微信团队」的体感）：
//   - 说清「发生了什么 / 是否成功 / 什么时候 / 我该做什么」；
//   - 不暴露完整 IP、Token、设备内部标识；
//   - 未确认的风险不写成「账号已被盗」。
func BuildPlan(ev Event) (Plan, bool) {
	if !ShouldNotify(ev.Type) {
		return Plan{}, false
	}
	risk := ev.Risk()
	when := ev.OccurredAt
	if when.IsZero() {
		when = nowFunc()
	}
	stamp := when.Local().Format("2006-01-02 15:04")

	switch ev.Type {
	case EventRegistered:
		body := "欢迎加入 AIM！你的账号已经创建成功。\n\n" +
			"现在可以添加好友、加入群聊，和你的朋友保持联系。\n" +
			"建议你在「设置 - 账号与安全」中检查登录设备，并留意异常登录提醒。"
		if name := ev.Metadata["user_name"]; name != "" {
			body += "\n\n你的 AIM 用户名：" + name
		}
		return Plan{Title: "欢迎加入 AIM", Body: body, RiskLevel: risk, Action: ActionAccountSecurity}, true

	case EventFirstLogin:
		body := "你的 AIM 账号已成功登录，欢迎回来。\n\n" +
			"如果这不是你本人的操作，请前往「设置 - 账号与安全」检查登录设备。"
		return Plan{Title: "登录成功提醒", Body: body, RiskLevel: risk, Action: ActionAccountDevices}, true

	case EventLogin:
		body := fmt.Sprintf("你的 AIM 账号已于 %s 登录成功。", stamp)
		if line := deviceLine(ev); line != "" {
			body += "\n设备：" + line
		}
		body += "\n\n如果这不是你本人的操作，请前往「设置 - 账号与安全」检查登录设备。"
		return Plan{Title: "登录成功提醒", Body: body, RiskLevel: risk, Action: ActionAccountDevices}, true

	case EventNewDeviceLogin:
		body := fmt.Sprintf("你的 AIM 账号刚刚在一台新设备上登录成功。\n\n时间：%s", stamp)
		if line := deviceLine(ev); line != "" {
			body += "\n设备：" + line
		}
		body += "\n\n如果这不是你本人的操作，请立即在「设置 - 账号与安全」中退出该设备并修改密码。"
		return Plan{Title: "新设备登录提醒", Body: body, RiskLevel: risk, Action: ActionAccountDevices}, true

	case EventSuspiciousLogin:
		body := fmt.Sprintf("安全提醒：我们检测到你的 AIM 账号存在异常登录活动。\n\n时间：%s", stamp)
		if line := deviceLine(ev); line != "" {
			body += "\n设备：" + line
		}
		body += "\n\n如果这不是你本人的操作，请及时检查账号安全并修改密码。"
		return Plan{Title: "安全提醒：检测到异常登录", Body: body, RiskLevel: risk, Action: ActionAccountSecurity}, true

	case EventPasswordChanged:
		return Plan{
			Title:     "账号密码已修改",
			Body:      fmt.Sprintf("你的 AIM 账号密码已于 %s 修改成功。\n\n如果这不是你本人的操作，请立即通过账户中心找回密码，并检查登录设备。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true

	case EventPasswordReset:
		return Plan{
			Title:     "账号密码已重置",
			Body:      fmt.Sprintf("你的 AIM 账号密码已于 %s 通过找回流程重置成功。\n\n如果这不是你本人的操作，请立即检查账号安全。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true

	case EventMFAEnabled:
		return Plan{
			Title:     "已开启两步验证",
			Body:      fmt.Sprintf("你的账号已于 %s 开启两步验证（MFA），之后登录需要额外验证。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true

	case EventMFADisabled:
		return Plan{
			Title:     "已关闭两步验证",
			Body:      fmt.Sprintf("你的账号已于 %s 关闭两步验证（MFA）。\n\n如果这不是你本人的操作，请立即重新开启并修改密码。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true

	case EventDeviceRevoked:
		body := fmt.Sprintf("你已于 %s 退出一台登录设备。", stamp)
		if line := deviceLine(ev); line != "" {
			body += "\n设备：" + line
		}
		body += "\n\n如果这不是你本人的操作，请立即修改密码。"
		return Plan{Title: "已退出登录设备", Body: body, RiskLevel: risk, Action: ActionAccountDevices}, true

	case EventDisabled:
		return Plan{
			Title:     "账号已被限制使用",
			Body:      fmt.Sprintf("你的 AIM 账号已于 %s 被限制使用。\n\n如需申诉或了解原因，请通过官方渠道联系支持。", stamp),
			RiskLevel: risk,
			Action:    ActionContactSupport,
		}, true

	case EventRestored:
		return Plan{
			Title:     "账号已恢复正常",
			Body:      fmt.Sprintf("你的 AIM 账号已于 %s 恢复正常使用。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true

	case EventSecurityChanged:
		return Plan{
			Title:     "账号安全设置已变更",
			Body:      fmt.Sprintf("你的账号安全设置已于 %s 发生变更。\n\n如果这不是你本人的操作，请立即检查账号安全。", stamp),
			RiskLevel: risk,
			Action:    ActionAccountSecurity,
		}, true
	}
	return Plan{}, false
}

// deviceLine 渲染一行人类可读的设备描述，只使用服务端可信字段。
func deviceLine(ev Event) string {
	platform := strings.TrimSpace(ev.DeviceType)
	if platform == "" {
		platform = strings.TrimSpace(ev.Platform)
	}
	label := ""
	switch strings.ToLower(platform) {
	case "android":
		label = "Android"
	case "ios":
		label = "iOS"
	case "web":
		label = "Web"
	case "desktop", "macos", "windows", "linux":
		label = "电脑端"
	}
	parts := make([]string, 0, 2)
	if label != "" {
		parts = append(parts, label)
	}
	if name := strings.TrimSpace(ev.DeviceName); name != "" && name != label {
		parts = append(parts, name)
	}
	return strings.Join(parts, " · ")
}