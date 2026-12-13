package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/aim-im/aim-server/v3/pkg/common/servererrs"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
)

// SeqConversation 是 database.SeqConversation 的 PostgreSQL 实现。
// 高水位持久化在 seq_conversations.max_seq，只增不减。
type SeqConversation struct {
	db *DB
}

func NewSeqConversation(db *DB) database.SeqConversation {
	return &SeqConversation{db: db}
}

func (s *SeqConversation) Malloc(ctx context.Context, conversationID string, size int64) (int64, error) {
	if size < 0 {
		return 0, errors.New("size must be greater than or equal to 0")
	}
	if size == 0 {
		return s.GetMaxSeq(ctx, conversationID)
	}
	tx, err := s.db.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`insert into seq_conversations(conversation_id, max_seq, min_seq) values($1, 0, 0)
		 on conflict (conversation_id) do nothing`, conversationID); err != nil {
		return 0, err
	}
	var persisted int64
	if err := tx.QueryRow(ctx,
		`select coalesce(max(seq), 0) from messages where conversation_id = $1`, conversationID).Scan(&persisted); err != nil {
		return 0, fmt.Errorf("seq safety: read persisted max seq of %s failed: %w", conversationID, err)
	}
	var cur int64
	if err := tx.QueryRow(ctx,
		`select max_seq from seq_conversations where conversation_id = $1 for update`, conversationID).Scan(&cur); err != nil {
		return 0, err
	}
	if cur < persisted {
		return 0, servererrs.ErrData.WrapMsg(fmt.Sprintf(
			"seq safety: seq high watermark %d is below persisted max seq %d for conversation %s, refuse to allocate",
			cur, persisted, conversationID))
	}
	next := cur + size
	if _, err := tx.Exec(ctx,
		`update seq_conversations set max_seq = $2, updated_at = now() where conversation_id = $1`,
		conversationID, next); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return next - size, nil
}

func (s *SeqConversation) GetMaxSeq(ctx context.Context, conversationID string) (int64, error) {
	var seq int64
	err := s.db.conn(ctx).QueryRow(ctx,
		`select max_seq from seq_conversations where conversation_id = $1`, conversationID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func (s *SeqConversation) SetMaxSeq(ctx context.Context, conversationID string, seq int64) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into seq_conversations(conversation_id, max_seq, min_seq) values($1, $2, 0)
		 on conflict (conversation_id) do update
		   set max_seq = greatest(seq_conversations.max_seq, excluded.max_seq), updated_at = now()`,
		conversationID, seq)
	return err
}

func (s *SeqConversation) GetMinSeq(ctx context.Context, conversationID string) (int64, error) {
	var seq int64
	err := s.db.conn(ctx).QueryRow(ctx,
		`select min_seq from seq_conversations where conversation_id = $1`, conversationID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func (s *SeqConversation) SetMinSeq(ctx context.Context, conversationID string, seq int64) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into seq_conversations(conversation_id, max_seq, min_seq) values($1, 0, $2)
		 on conflict (conversation_id) do update set min_seq = excluded.min_seq, updated_at = now()`,
		conversationID, seq)
	return err
}
