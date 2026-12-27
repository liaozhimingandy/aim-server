// Package convid 是 AIM 会话 ID 的唯一生成与解析入口（AIM ID Standard 1.1）。
//
// 背景：v1.0 用 "_" 拼接双方 user_id 得到单聊会话 ID，而 user_id 自身带 "u_" 前缀，
// 于是 "si_u_A_u_B" 无法用 "_" 切开——所有「从会话 ID 反解参与人」的代码都必须
// 依靠调用方自己那一侧做锚点，一旦漏了就静默出错（历史缺陷：ephemeral 广播、
// reaction 会话鉴权）。
//
// 1.1 的规则：
//  1. 分隔符改用 "$"。user_id / group_id 只由 [0-9a-z_] 组成，不含 "$"，因此
//     "si_<a>$<b>" 可以被 SplitN($, 2) 无歧义切开，解析不再依赖锚点。
//     选 "$" 而不是 "."：SDK Core 本地库按 "im_message_<conversationID>" 建表，
//     而 GORM 会把表名里的 "." 当成 schema 分隔符，"." 会让本地表直接建错。
//  2. 成员顺序固定按字典序升序，双方独立推导出同一个 ID（确定性键，可离线计算）。
//  3. 前缀语义固定：si_ 单聊 / sn_ 单聊通知 / n_ 通知 / g_ 写群 / sg_ 读群。
//
// 各端必须保持一致：服务端 pkg/common/convid、SDK Core internal/utils、
// Android ConversationIds、iOS ConversationIDs、Web conversation 工具函数。
package convid

import (
	"sort"
	"strings"
)

const (
	// Sep 是复合会话 ID 内部的成员分隔符：不会出现在 user_id/group_id 中，
	// 也不会被 GORM 误当 schema 分隔符，还能安全出现在 SQLite 标识符里。
	Sep = "$"

	prefixSingle       = "si_"
	prefixSingleNotify = "sn_"
	prefixNotify       = "n_"
	prefixWriteGroup   = "g_"
	prefixGroup        = "sg_"
)

// SortedPair 返回按字典序升序排列的两个 ID，保证双方推导结果一致。
func SortedPair(a, b string) (string, string) {
	if a <= b {
		return a, b
	}
	return b, a
}

// Single 生成单聊会话 ID：si_<a>.<b>。
func Single(a, b string) string {
	x, y := SortedPair(a, b)
	return prefixSingle + x + Sep + y
}

// SingleNotification 生成单聊通知会话 ID：sn_<a>.<b>。
func SingleNotification(a, b string) string {
	x, y := SortedPair(a, b)
	return prefixSingleNotify + x + Sep + y
}

// Notification 生成通知会话 ID：单聊 n_<a>.<b>，群聊 n_<groupID>。
func Notification(a, b string) string {
	x, y := SortedPair(a, b)
	return prefixNotify + x + Sep + y
}

// NotificationGroup 生成群通知会话 ID：n_<groupID>。
func NotificationGroup(groupID string) string { return prefixNotify + groupID }

// SelfNotification 生成"给自己"的通知会话 ID：n_<u>.<u>。
func SelfNotification(userID string) string {
	return prefixNotify + userID + Sep + userID
}

// Group 生成读群会话 ID：sg_<groupID>。
func Group(groupID string) string { return prefixGroup + groupID }

// GroupShort 生成写群会话 ID：g_<groupID>。
func GroupShort(groupID string) string { return prefixWriteGroup + groupID }

// NotificationOfSingle 把单聊会话 ID 换成同一对成员的通知会话 ID。
// si_<a>.<b> → n_<a>.<b>；非单聊（群聊/已是通知）一律返回空，避免误用。
func NotificationOfSingle(conversationID string) string {
	a, b, ok := SplitSingle(conversationID)
	if !ok {
		return ""
	}
	return Notification(a, b)
}

// SplitSingle 从单聊会话 ID 里解析出双方 user_id。
// 解析 1.1 的 "$" 分隔形式；1.0 的"_"形式无法无歧义解析，直接返回 ok=false，
// 调用方必须改用会话记录（im_conversation）取参与人，不允许退化成按 "_" 盲切。
func SplitSingle(conversationID string) (a, b string, ok bool) {
	rest, found := strings.CutPrefix(conversationID, prefixSingle)
	if !found {
		return "", "", false
	}
	parts := strings.SplitN(rest, Sep, 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	if parts[0] > parts[1] {
		parts[0], parts[1] = parts[1], parts[0]
	}
	return parts[0], parts[1], true
}

// IsSingle 判断是否为单聊会话 ID。
func IsSingle(conversationID string) bool { return strings.HasPrefix(conversationID, prefixSingle) }

// IsGroup 判断是否为群会话 ID（写群 g_ / 读群 sg_）。
func IsGroup(conversationID string) bool {
	return strings.HasPrefix(conversationID, prefixWriteGroup) || strings.HasPrefix(conversationID, prefixGroup)
}

// IsNotification 判断是否为通知会话 ID。
func IsNotification(conversationID string) bool {
	return strings.HasPrefix(conversationID, prefixNotify)
}

// GroupIDOf 从群会话 ID 里取出 group_id；非群会话返回空。
func GroupIDOf(conversationID string) string {
	if rest, ok := strings.CutPrefix(conversationID, prefixGroup); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(conversationID, prefixWriteGroup); ok {
		return rest
	}
	return ""
}

// SortIDs 就地升序排序，供多成员场景复用。
func SortIDs(ids []string) { sort.Strings(ids) }
