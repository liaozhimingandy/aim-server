// Package conversationutil 保留历史函数名，实际实现统一委托给 pkg/common/convid，
// 避免出现第二套会话 ID 规则。新代码请直接用 convid。
package conversationutil

import (
	"aim/aim-server/pkg/common/convid"
)

func GenConversationIDForSingle(sendID, recvID string) string {
	return convid.Single(sendID, recvID)
}

func GenConversationUniqueKeyForGroup(groupID string) string {
	return groupID
}

func GenGroupConversationID(groupID string) string {
	return convid.Group(groupID)
}

func IsGroupConversationID(conversationID string) bool {
	return convid.IsGroup(conversationID)
}

func IsNotificationConversationID(conversationID string) bool {
	return convid.IsNotification(conversationID)
}

func GenConversationUniqueKeyForSingle(sendID, recvID string) string {
	a, b := convid.SortedPair(sendID, recvID)
	return a + convid.Sep + b
}

// GetNotificationConversationIDByConversationID 把会话 ID 换成对应的通知会话 ID：
// 单聊 si_<a>.<b> → n_<a>.<b>，群聊 sg_/g_<gid> → n_<gid>，已是通知则原样返回。
func GetNotificationConversationIDByConversationID(conversationID string) string {
	if convid.IsNotification(conversationID) {
		return conversationID
	}
	if a, b, ok := convid.SplitSingle(conversationID); ok {
		return convid.Notification(a, b)
	}
	if convid.IsGroup(conversationID) {
		return convid.NotificationGroup(convid.GroupIDOf(conversationID))
	}
	return ""
}

func GetSelfNotificationConversationID(userID string) string {
	return convid.SelfNotification(userID)
}

func GetSeqsBeginEnd(seqs []int64) (int64, int64) {
	if len(seqs) == 0 {
		return 0, 0
	}
	return seqs[0], seqs[len(seqs)-1]
}
