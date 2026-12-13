package pg

import (
	"context"
	"errors"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type SeqUserStore struct {
	db *DB
}

func NewSeqUser(db *DB) database.SeqUser {
	return &SeqUserStore{db: db}
}

func (s *SeqUserStore) get(ctx context.Context, conversationID, userID string, column string) (int64, error) {
	var seq int64
	err := s.db.conn(ctx).QueryRow(ctx, `select `+column+` from seq_users where user_id=$1 and conversation_id=$2`, userID, conversationID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		// 与 Mongo 语义保持一致：不存在该用户的已读/最大/最小 seq 记录时视为 0，
		// 由上层的 min/max 逻辑继续处理，避免把"尚无记录"当成错误向上冒泡。
		return 0, nil
	}
	return seq, errs.Wrap(err)
}

func (s *SeqUserStore) set(ctx context.Context, conversationID, userID string, column string, seq int64) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into seq_users(user_id, conversation_id, `+column+`) values($1,$2,$3)
		 on conflict (user_id, conversation_id) do update set `+column+`=excluded.`+column,
		userID, conversationID, seq)
	return errs.Wrap(err)
}

func (s *SeqUserStore) GetUserMaxSeq(ctx context.Context, conversationID, userID string) (int64, error) {
	return s.get(ctx, conversationID, userID, "max_seq")
}

func (s *SeqUserStore) SetUserMaxSeq(ctx context.Context, conversationID, userID string, seq int64) error {
	return s.set(ctx, conversationID, userID, "max_seq", seq)
}

func (s *SeqUserStore) GetUserMinSeq(ctx context.Context, conversationID, userID string) (int64, error) {
	return s.get(ctx, conversationID, userID, "min_seq")
}

func (s *SeqUserStore) SetUserMinSeq(ctx context.Context, conversationID, userID string, seq int64) error {
	return s.set(ctx, conversationID, userID, "min_seq", seq)
}

func (s *SeqUserStore) GetUserReadSeq(ctx context.Context, conversationID, userID string) (int64, error) {
	return s.get(ctx, conversationID, userID, "read_seq")
}

func (s *SeqUserStore) SetUserReadSeq(ctx context.Context, conversationID, userID string, seq int64) error {
	return s.set(ctx, conversationID, userID, "read_seq", seq)
}

func (s *SeqUserStore) GetUserReadSeqs(ctx context.Context, userID string, conversationIDs []string) (map[string]int64, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rs, err := s.db.conn(ctx).Query(ctx,
		`select conversation_id, read_seq from seq_users where user_id=$1 and conversation_id = any($2)`,
		userID, conversationIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	res := make(map[string]int64, len(conversationIDs))
	for rs.Next() {
		var (
			cid string
			seq int64
		)
		if err := rs.Scan(&cid, &seq); err != nil {
			return nil, errs.Wrap(err)
		}
		res[cid] = seq
	}
	return res, errs.Wrap(rs.Err())
}
