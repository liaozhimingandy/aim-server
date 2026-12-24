package push

import (
	"encoding/json"
	"strings"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
)

const atMePushTitle = "有人@你"

type atPushMention struct {
	Type   string `json:"type"`
	UserID string `json:"userID"`
}

// parseAtPushTargets 从 AtText content 提取正文、被 @ 用户和是否 @所有人。
// mentions 优先；历史消息没有 mentions 时回退 atUserList。
func parseAtPushTargets(msg *sdkws.MsgData) (text string, users map[string]struct{}, all bool) {
	var raw struct {
		Text       string          `json:"text"`
		AtUserList []string        `json:"atUserList"`
		Mentions   []atPushMention `json:"mentions"`
	}
	if err := json.Unmarshal(msg.Content, &raw); err != nil {
		t := strings.TrimSpace(string(msg.Content))
		return t, nil, false
	}
	text = raw.Text
	users = make(map[string]struct{})
	if len(raw.Mentions) > 0 {
		for _, m := range raw.Mentions {
			if m.Type == "all" {
				all = true
				continue
			}
			if m.Type == "user" && m.UserID != "" {
				users[m.UserID] = struct{}{}
			}
		}
		return text, users, all
	}
	for _, uid := range raw.AtUserList {
		if uid == constant.AtAllString {
			all = true
			continue
		}
		if uid != "" {
			users[uid] = struct{}{}
		}
	}
	return text, users, all
}

// partitionAtMentionRecipients 只把被 @ 的离线接收者归入专属提醒组；
// @所有人 时所有接收者都属于提醒范围。未命中 @ 的用户不会收到“有人@你”。
func partitionAtMentionRecipients(msg *sdkws.MsgData, userIDs []string) (mentioned, others []string, text string) {
	text, users, all := parseAtPushTargets(msg)
	for _, uid := range userIDs {
		if all {
			mentioned = append(mentioned, uid)
			continue
		}
		if _, ok := users[uid]; ok {
			mentioned = append(mentioned, uid)
		} else {
			others = append(others, uid)
		}
	}
	return mentioned, others, text
}
