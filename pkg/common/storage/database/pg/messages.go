package pg

import (
	"context"
	"fmt"
)

// MsgRow 是 messages 表的关系型行表示。
// 消息以独立行保存，不再使用“单文档 + msgs 数组”。
type MsgRow struct {
	ServerMsgID      string
	ConversationID   string
	Seq              int64
	ClientMsgID      string
	SenderID         string
	RecvID           string
	GroupID          string
	SessionType      int32
	MsgFrom          int32
	ContentType      int32
	Content          string
	SenderPlatformID int32
	SenderNickname   string
	SenderFaceURL    string
	Status           int32
	IsRead           bool
	Options          []byte // jsonb
	OfflinePush      []byte // jsonb
	AtUserIDList     []string
	AttachedInfo     string
	Ex               string
	SendTime         int64
	CreateTime       int64
	UpdateTime       int64
}

// MessageStore 提供行式消息读写。
type MessageStore struct {
	db *DB
}

func NewMessageStore(db *DB) *MessageStore {
	return &MessageStore{db: db}
}

// BatchInsert 批量写入消息。
// ON CONFLICT DO NOTHING 保证 Kafka 重放 / 重复投递不会生成重复消息，
// (conversation_id, seq) 唯一约束保证同一会话内 seq 不复用。
func (s *MessageStore) BatchInsert(ctx context.Context, rows []MsgRow) (inserted int, err error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := s.db.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, r := range rows {
		tag, err := tx.Exec(ctx,
			`insert into im_message(server_msg_id, conversation_id, seq, client_msg_id, sender_id, recv_id, group_id,
			    session_type, msg_from, content_type, content, sender_platform_id, sender_nickname, sender_face_url,
			    status, is_read, options, offline_push, at_user_id_list, attached_info, ex,
			    send_time, create_time, update_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24)
			 on conflict (server_msg_id) do nothing`,
			r.ServerMsgID, r.ConversationID, r.Seq, r.ClientMsgID, r.SenderID, r.RecvID, r.GroupID,
			r.SessionType, r.MsgFrom, r.ContentType, r.Content, r.SenderPlatformID, r.SenderNickname, r.SenderFaceURL,
			r.Status, r.IsRead, nullableJSON(r.Options), nullableJSON(r.OfflinePush), r.AtUserIDList,
			r.AttachedInfo, r.Ex, r.SendTime, r.CreateTime, r.UpdateTime)
		if err != nil {
			return inserted, fmt.Errorf("insert message server_msg_id=%s: %w", r.ServerMsgID, err)
		}
		inserted += int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return inserted, err
	}
	return inserted, nil
}

func nullableJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// GetBySeqs 按会话 + seq 批量读取（增量同步/补拉用）。
func (s *MessageStore) GetBySeqs(ctx context.Context, conversationID string, seqs []int64) ([]MsgRow, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	rows, err := s.db.conn(ctx).Query(ctx, msgSelectSQL+` where conversation_id=$1 and seq = any($2) order by seq`,
		conversationID, seqs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMsgRows(rows)
}

// ListBySeqRange 按 seq 区间分页（游标分页，start 为上一页最后 seq）。
func (s *MessageStore) ListBySeqRange(ctx context.Context, conversationID string, startSeq, endSeq int64, limit int) ([]MsgRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.conn(ctx).Query(ctx,
		msgSelectSQL+` where conversation_id=$1 and seq > $2 and seq <= $3 order by seq limit $4`,
		conversationID, startSeq, endSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMsgRows(rows)
}

// MaxSeq 返回会话已持久化的最大 seq；无消息返回 0。
func (s *MessageStore) MaxSeq(ctx context.Context, conversationID string) (int64, error) {
	var seq int64
	err := s.db.conn(ctx).QueryRow(ctx,
		`select coalesce(max(seq),0) from im_message where conversation_id=$1`, conversationID).Scan(&seq)
	return seq, err
}

const msgSelectSQL = `select server_msg_id, conversation_id, seq, client_msg_id, sender_id, recv_id, group_id,
	session_type, msg_from, content_type, content, sender_platform_id, sender_nickname, sender_face_url,
	status, is_read, options, offline_push, at_user_id_list, attached_info, ex,
	send_time, create_time, update_time from im_message`

type msgScanner interface {
	Scan(dest ...any) error
	Next() bool
	Close()
	Err() error
}

func scanMsgRows(rs msgScanner) ([]MsgRow, error) {
	var out []MsgRow
	for rs.Next() {
		var (
			r      MsgRow
			opts   []byte
			off    []byte
			atList []string
		)
		if err := rs.Scan(&r.ServerMsgID, &r.ConversationID, &r.Seq, &r.ClientMsgID, &r.SenderID, &r.RecvID, &r.GroupID,
			&r.SessionType, &r.MsgFrom, &r.ContentType, &r.Content, &r.SenderPlatformID, &r.SenderNickname, &r.SenderFaceURL,
			&r.Status, &r.IsRead, &opts, &off, &atList, &r.AttachedInfo, &r.Ex,
			&r.SendTime, &r.CreateTime, &r.UpdateTime); err != nil {
			return nil, err
		}
		r.Options, r.OfflinePush, r.AtUserIDList = opts, off, atList
		out = append(out, r)
	}
	return out, rs.Err()
}
