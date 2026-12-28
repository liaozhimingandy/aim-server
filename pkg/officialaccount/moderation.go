package officialaccount

// 内容人工审核的最小闭环（P2 验收补齐项）。
//
// 定位：平台对「需要预审」的账号提供人工审核闸门，不做伪造的自动审核。
//   - require_content_review 由平台管理员按账号设置（不是按 category 硬编码）；
//   - 运营点击发布时，若账号需要预审且内容未通过审核，只能进入待审，不能对外可见；
//   - 审核通过后由平台侧把内容置为 PUBLISHED，驳回则回到 DRAFT 并附原因；
//   - 无论是否需要预审，平台都可以对已发布内容执行下架（TAKEDOWN）。

const (
	ModerationNone     = "NONE"     // 不需要审核（账号未开启预审）
	ModerationPending  = "PENDING"  // 待平台审核
	ModerationApproved = "APPROVED" // 审核通过
	ModerationRejected = "REJECTED" // 审核驳回
)

// PublishDecision 决定「点击发布」后的实际结果。
//
// 返回：
//   - newStatus：内容应写入的 post.status；
//   - newModeration：内容应写入的 moderation_status；
//   - needReview：是否进入了待审（调用方据此返回 PENDING_REVIEW 给客户端）。
func PublishDecision(requireReview bool, currentModeration string) (newStatus string, newModeration string, needReview bool) {
	if !requireReview {
		return "PUBLISHED", ModerationNone, false
	}
	if currentModeration == ModerationApproved {
		return "PUBLISHED", ModerationApproved, false
	}
	return "DRAFT", ModerationPending, true
}

// ModerationVisible 判断该审核状态的内容是否能被非成员看到。
func ModerationVisible(moderation string) bool {
	return moderation == ModerationNone || moderation == ModerationApproved || moderation == ""
}

// ValidModerationAction 校验平台审核动作。
func ValidModerationAction(action string) bool {
	switch action {
	case "APPROVE", "REJECT", "TAKEDOWN":
		return true
	}
	return false
}