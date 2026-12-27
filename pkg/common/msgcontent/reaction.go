package msgcontent

import (
	"encoding/json"
	"strings"

	"github.com/aim-im/aim-tools/errs"
)

// Reaction 是「消息回应」的统一协议定义，独立于 Sticker 消息与普通聊天消息。
//
// 它不作为聊天消息落库，也不占用会话 seq：实体保存在 im_message_reaction，
// 读写都走 /msg/reaction/* 接口，因此不会出现在聊天记录、会话预览和未读计数里。
// SDK Core 的 sdk_struct.Reaction 与本结构字段一一对应，Android/iOS 只做展示。
type Reaction struct {
	// MessageID 是被回应的服务端消息 ID（sdkws.MsgData.ServerMsgID），由服务端校验真实存在。
	MessageID string `json:"messageID"`
	// ConversationID 仅用于访问校验与按会话拉取，服务端会用消息真实会话覆盖。
	ConversationID string `json:"conversationID,omitempty"`
	// Emoji 必须命中白名单，避免任意文本冒充回应。
	Emoji string `json:"emoji"`
	// Action 为 add / remove。
	Action string `json:"action,omitempty"`
}

const (
	ReactionActionAdd    = "add"
	ReactionActionRemove = "remove"

	// MaxReactionMessageIDLen 与服务端 im_message_reaction.message_id 列宽保持一致。
	MaxReactionMessageIDLen = 128
	// MaxReactionEmojiLen 与 im_message_reaction.emoji 列宽保持一致。
	MaxReactionEmojiLen = 32
)

// AllowedReactions 是产品约定的 6 个回应，顺序即客户端快捷栏顺序。
var AllowedReactions = []string{"👍", "❤️", "😂", "😮", "😢", "🙏"}

// IsAllowedReaction 判断表情是否在允许集合内（精确匹配，不做空白归一）。
func IsAllowedReaction(emoji string) bool {
	for _, allowed := range AllowedReactions {
		if emoji == allowed {
			return true
		}
	}
	return false
}

// ReactionSummary 是单条消息的回应聚合结果：同一 emoji 只出现一次，附带回应人列表。
type ReactionSummary struct {
	Emoji   string   `json:"emoji"`
	Count   int      `json:"count"`
	UserIDs []string `json:"userIDs"`
}

// Validate 校验请求参数。错误一律返回 ErrArgs，便于 API 层统一映射成参数错误。
func (r Reaction) Validate() error {
	if err := r.validateTarget(); err != nil {
		return err
	}
	if !IsAllowedReaction(r.Emoji) {
		return errs.ErrArgs.WrapMsg("unsupported reaction emoji")
	}
	if r.Emoji == "" || len([]rune(r.Emoji)) > MaxReactionEmojiLen {
		return errs.ErrArgs.WrapMsg("reaction emoji length invalid")
	}
	switch r.Action {
	case "", ReactionActionAdd, ReactionActionRemove:
	default:
		return errs.ErrArgs.WrapMsg("unknown reaction action")
	}
	return nil
}

func (r Reaction) validateTarget() error {
	if strings.TrimSpace(r.MessageID) == "" {
		return errs.ErrArgs.WrapMsg("messageID is required")
	}
	if len(r.MessageID) > MaxReactionMessageIDLen {
		return errs.ErrArgs.WrapMsg("messageID too long")
	}
	if len(r.ConversationID) > MaxReactionMessageIDLen {
		return errs.ErrArgs.WrapMsg("conversationID too long")
	}
	return nil
}

// ParseReaction 解析客户端上报的 Reaction JSON，并做完整校验。
func ParseReaction(content string) (Reaction, error) {
	var r Reaction
	if strings.TrimSpace(content) == "" {
		return r, errs.ErrArgs.WrapMsg("reaction content is empty")
	}
	if err := json.Unmarshal([]byte(content), &r); err != nil {
		return r, errs.ErrArgs.WrapMsg("reaction content is not valid json")
	}
	r.MessageID = strings.TrimSpace(r.MessageID)
	r.ConversationID = strings.TrimSpace(r.ConversationID)
	if err := r.Validate(); err != nil {
		return r, err
	}
	return r, nil
}

// ReactionRow 是 im_message_reaction 的一行（userID 只能来自服务端查询，绝不来自客户端）。
type ReactionRow struct {
	MessageID string
	UserID    string
	Emoji     string
}

// AggregateReactions 把「一行一个用户回应」压成按 emoji 聚合的摘要，保持白名单顺序，
// 同一 emoji 内响应人按输入顺序去重，方便客户端直接渲染。
func AggregateReactions(rows []ReactionRow) []ReactionSummary {
	if len(rows) == 0 {
		return nil
	}
	type bucket struct {
		count   int
		userIDs []string
		seen    map[string]bool
	}
	buckets := make(map[string]*bucket, len(AllowedReactions))
	for _, row := range rows {
		b, ok := buckets[row.Emoji]
		if !ok {
			b = &bucket{seen: make(map[string]bool, 2)}
			buckets[row.Emoji] = b
		}
		key := row.MessageID + "|" + row.UserID
		if b.seen[key] {
			continue
		}
		b.count++
		b.userIDs = append(b.userIDs, row.UserID)
		b.seen[key] = true
	}
	out := make([]ReactionSummary, 0, len(buckets))
	for _, emoji := range AllowedReactions {
		if b, ok := buckets[emoji]; ok && b.count > 0 {
			out = append(out, ReactionSummary{Emoji: emoji, Count: b.count, UserIDs: b.userIDs})
		}
	}
	// 白名单之外的历史表情（例如后续新增）也不能丢，按字典序追加。
	for emoji, b := range buckets {
		if IsAllowedReaction(emoji) || b.count == 0 {
			continue
		}
		out = append(out, ReactionSummary{Emoji: emoji, Count: b.count, UserIDs: b.userIDs})
	}
	return out
}
