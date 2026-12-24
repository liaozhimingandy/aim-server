package api

import (
	"context"
	"strings"

	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database/pg"

	"github.com/aim-im/aim-tools/apiresp"
	"github.com/gin-gonic/gin"
)

// ReactionApi 提供消息回应（Reaction）的持久化与聚合读取。
//
// 安全边界：操作人身份一律取自认证 Token（mcontext.GetOpUserID），
// 客户端传入的 userID 即使存在也会被忽略；消息真实存在与会话访问权在写入前校验。
type ReactionApi struct {
	db *pg.DB
}

func NewReactionApi(ctx context.Context, cfg *Config) *ReactionApi {
	api := &ReactionApi{}
	if cfg == nil {
		return api
	}
	db, err := pg.OpenShared(ctx, cfg.Postgres)
	if err != nil {
		// Reaction 是增量能力，存储不可用时不影响 IM 主流程启动。
		return api
	}
	api.db = db
	return api
}

func (r *ReactionApi) ready(c *gin.Context) bool {
	if r == nil || r.db == nil || r.db.Pool == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("reaction storage unavailable"))
		return false
	}
	return true
}

type reactionMessage struct {
	ConversationID string
	SendID         string
	RecvID         string
	GroupID        string
	Status         int32
}

// resolveMessage 读取消息真实归属，客户端传入的 conversationID 只作为一致性校验。
func (r *ReactionApi) resolveMessage(ctx context.Context, messageID string) (reactionMessage, bool, error) {
	var m reactionMessage
	err := r.db.Pool.QueryRow(ctx, `select conversation_id, sender_id, recv_id, group_id, status
from im_message where server_msg_id = $1 limit 1`, messageID).
		Scan(&m.ConversationID, &m.SendID, &m.RecvID, &m.GroupID, &m.Status)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return m, false, nil
		}
		return m, false, err
	}
	return m, true, nil
}

// canAccess 校验操作人是否有权访问该消息所在会话。
// 群聊查群成员表；单聊要求操作人是收发双方之一。
func (r *ReactionApi) canAccess(ctx context.Context, uid string, m reactionMessage) (bool, error) {
	if m.GroupID != "" || strings.HasPrefix(m.ConversationID, "sg_") {
		groupID := m.GroupID
		if groupID == "" {
			groupID = strings.TrimPrefix(m.ConversationID, "sg_")
		}
		var exists bool
		err := r.db.Pool.QueryRow(ctx, `select exists(select 1 from group_member where group_id = $1 and user_id = $2)`,
			groupID, uid).Scan(&exists)
		if err != nil {
			return false, err
		}
		return exists, nil
	}
	return uid == m.SendID || uid == m.RecvID, nil
}

type reactionRequest struct {
	MessageID      string `json:"messageID"`
	ConversationID string `json:"conversationID"`
	Emoji          string `json:"emoji"`
}

// AddReaction 幂等：同一 (message, user, emoji) 重复调用不会产生第二行。
func (r *ReactionApi) AddReaction(c *gin.Context) {
	if !r.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req reactionRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	target, ok, err := r.authorize(c, uid, req.MessageID, req.ConversationID, req.Emoji)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if !ok {
		return
	}
	if _, err := r.db.Pool.Exec(c.Request.Context(), `insert into im_message_reaction(message_id, conversation_id, user_id, emoji)
values ($1,$2,$3,$4) on conflict (message_id, user_id, emoji) do nothing`,
		req.MessageID, target.ConversationID, uid, req.Emoji); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	r.respondSummary(c, req.MessageID)
}

// RemoveReaction 幂等：重复取消不报错。
func (r *ReactionApi) RemoveReaction(c *gin.Context) {
	if !r.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req reactionRequest
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	if _, ok, err := r.authorize(c, uid, req.MessageID, req.ConversationID, req.Emoji); err != nil {
		apiresp.GinError(c, err)
		return
	} else if !ok {
		return
	}
	if _, err := r.db.Pool.Exec(c.Request.Context(), `delete from im_message_reaction
where message_id = $1 and user_id = $2 and emoji = $3`, req.MessageID, uid, req.Emoji); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	r.respondSummary(c, req.MessageID)
}

// authorize 校验表情白名单、消息存在性与会话访问权，三种情况都会直接写回错误响应。
func (r *ReactionApi) authorize(c *gin.Context, uid, messageID, conversationID, emoji string) (reactionMessage, bool, error) {
	req := msgcontent.Reaction{MessageID: strings.TrimSpace(messageID), ConversationID: conversationID, Emoji: emoji}
	if err := req.Validate(); err != nil {
		apiresp.GinError(c, err)
		return reactionMessage{}, false, nil
	}
	target, found, err := r.resolveMessage(c.Request.Context(), req.MessageID)
	if err != nil {
		return reactionMessage{}, false, servererrs.ErrInternalServer.WrapMsg(err.Error())
	}
	if !found {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("message not found"))
		return reactionMessage{}, false, nil
	}
	allowed, err := r.canAccess(c.Request.Context(), uid, target)
	if err != nil {
		return reactionMessage{}, false, servererrs.ErrInternalServer.WrapMsg(err.Error())
	}
	if !allowed {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("no access to this conversation"))
		return reactionMessage{}, false, nil
	}
	return target, true, nil
}

func (r *ReactionApi) respondSummary(c *gin.Context, messageID string) {
	summary, err := r.loadSummary(c.Request.Context(), messageID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"messageID": messageID, "reactions": summary})
}

func (r *ReactionApi) loadSummary(ctx context.Context, messageID string) ([]msgcontent.ReactionSummary, error) {
	rows, err := r.db.Pool.Query(ctx, `select message_id, user_id, emoji from im_message_reaction
where message_id = $1 order by created_at asc`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]msgcontent.ReactionRow, 0, 8)
	for rows.Next() {
		var row msgcontent.ReactionRow
		if err := rows.Scan(&row.MessageID, &row.UserID, &row.Emoji); err != nil {
			return nil, err
		}
		list = append(list, row)
	}
	return msgcontent.AggregateReactions(list), rows.Err()
}

// ListReactions 拉取一批消息的回应：用于打开会话、离线补同步、多设备同步。
// 传 messageIDs 精确拉取；不传则返回该会话最近回应过的消息（最多 200 条消息）。
func (r *ReactionApi) ListReactions(c *gin.Context) {
	if !r.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req struct {
		ConversationID string   `json:"conversationID"`
		MessageIDs     []string `json:"messageIDs"`
	}
	if err := bindOptionalJSON(c, &req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	conversationID := strings.TrimSpace(req.ConversationID)
	if conversationID == "" && len(req.MessageIDs) == 0 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("conversationID or messageIDs is required"))
		return
	}
	// 会话级访问校验：单聊会话 ID 内含双方 uid，群聊查成员表。
	if conversationID != "" {
		allowed, err := r.canAccessConversation(c.Request.Context(), uid, conversationID)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		if !allowed {
			apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("no access to this conversation"))
			return
		}
	}

	query := `select message_id, user_id, emoji from im_message_reaction where conversation_id = $1`
	args := []any{conversationID}
	if len(req.MessageIDs) > 0 && conversationID != "" {
		query = `select message_id, user_id, emoji from im_message_reaction where conversation_id = $1 and message_id = any($2)`
		args = append(args, req.MessageIDs)
	} else if len(req.MessageIDs) > 0 {
		query = `select message_id, user_id, emoji from im_message_reaction where message_id = any($1)`
		args = []any{req.MessageIDs}
	}
	if conversationID != "" && len(req.MessageIDs) == 0 {
		// 只取最近回应过的 200 条消息，避免大群全量扫描。
		query = `select message_id, user_id, emoji from im_message_reaction
where message_id in (select message_id from im_message_reaction where conversation_id = $1
  group by message_id order by max(created_at) desc limit 200)
order by created_at asc`
	}

	rows, err := r.db.Pool.Query(c.Request.Context(), query, args...)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()

	byMessage := make(map[string][]msgcontent.ReactionRow)
	order := make([]string, 0, 16)
	for rows.Next() {
		var row msgcontent.ReactionRow
		if err := rows.Scan(&row.MessageID, &row.UserID, &row.Emoji); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		if _, seen := byMessage[row.MessageID]; !seen {
			order = append(order, row.MessageID)
		}
		byMessage[row.MessageID] = append(byMessage[row.MessageID], row)
	}
	if err := rows.Err(); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}

	type messageReactions struct {
		MessageID string                       `json:"messageID"`
		Reactions []msgcontent.ReactionSummary `json:"reactions"`
	}
	out := make([]messageReactions, 0, len(order))
	for _, id := range order {
		out = append(out, messageReactions{MessageID: id, Reactions: msgcontent.AggregateReactions(byMessage[id])})
	}
	apiresp.GinSuccess(c, gin.H{"items": out})
}

func (r *ReactionApi) canAccessConversation(ctx context.Context, uid, conversationID string) (bool, error) {
	if strings.HasPrefix(conversationID, "sg_") {
		groupID := strings.TrimPrefix(conversationID, "sg_")
		var exists bool
		err := r.db.Pool.QueryRow(ctx, `select exists(select 1 from group_member where group_id = $1 and user_id = $2)`,
			groupID, uid).Scan(&exists)
		return exists, err
	}
	if strings.HasPrefix(conversationID, "si_") {
		rest := strings.TrimPrefix(conversationID, "si_")
		for _, part := range strings.Split(rest, "_") {
			if part == uid {
				return true, nil
			}
		}
		return false, nil
	}
	// 通知会话等其它形态不允许通过 Reaction 接口探测。
	return false, nil
}
