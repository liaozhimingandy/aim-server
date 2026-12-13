package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/log"
)

// reservedLease 与 MongoDB 实现保持一致：RESERVED 超过该时长可被后续请求接管。
const reservedLease = 60 * time.Second

// MsgIdempotency 是 database.MsgIdempotency 的 PostgreSQL 实现。
// 并发安全由主键 idempotency_key 与唯一约束 (conversation_id,sender_id,client_msg_id) 保证。
type MsgIdempotency struct {
	db *DB
}

func NewMsgIdempotency(db *DB) database.MsgIdempotency {
	return &MsgIdempotency{db: db}
}

func (*MsgIdempotency) IdempotencyKey(conversationID, senderID, clientMsgID string) string {
	return conversationID + "|" + senderID + "|" + clientMsgID
}

func scanRecord(row pgx.Row) (*model.MsgIdempotency, error) {
	var r model.MsgIdempotency
	if err := row.Scan(&r.Key, &r.ConversationID, &r.SenderID, &r.ClientMsgID, &r.ServerMsgID,
		&r.SendTime, &r.Seq, &r.Status, &r.CreateTime, &r.UpdateTime); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *MsgIdempotency) Reserve(ctx context.Context, conversationID, senderID, clientMsgID, serverMsgID string, sendTime int64) (*model.MsgIdempotency, bool, error) {
	key := m.IdempotencyKey(conversationID, senderID, clientMsgID)
	now := time.Now().UnixMilli()
	rec := &model.MsgIdempotency{
		Key:            key,
		ConversationID: conversationID,
		SenderID:       senderID,
		ClientMsgID:    clientMsgID,
		ServerMsgID:    serverMsgID,
		SendTime:       sendTime,
		Status:         model.MsgIdempotencyStatusReserved,
		CreateTime:     now,
		UpdateTime:     now,
	}
	tag, err := m.db.conn(ctx).Exec(ctx,
		`insert into msg_idempotency(idempotency_key, conversation_id, sender_id, client_msg_id, server_msg_id,
		    send_time, seq, status, create_time, update_time)
		 values($1,$2,$3,$4,$5,$6,0,$7,$8,$9) on conflict (idempotency_key) do nothing`,
		key, conversationID, senderID, clientMsgID, serverMsgID, sendTime,
		model.MsgIdempotencyStatusReserved, now, now)
	if err != nil {
		return nil, false, err
	}
	// 插入成功（rowsAffected=1）说明本次请求抢占了占位记录。
	if tag.RowsAffected() == 1 {
		return rec, true, nil
	}
	existing, err := m.Get(ctx, conversationID, senderID, clientMsgID)
	if err != nil {
		return nil, false, err
	}
	if existing == nil {
		return nil, false, nil
	}
	if existing.Status == model.MsgIdempotencyStatusReserved && now-existing.CreateTime > reservedLease.Milliseconds() {
		taken, err := scanRecord(m.db.conn(ctx).QueryRow(ctx,
			`update msg_idempotency
			    set server_msg_id=$5, send_time=$6, create_time=$7, update_time=$7
			  where idempotency_key=$1 and status=$2 and create_time < $3
			  returning idempotency_key, conversation_id, sender_id, client_msg_id, server_msg_id,
			          send_time, seq, status, create_time, update_time`,
			key, model.MsgIdempotencyStatusReserved, now-reservedLease.Milliseconds(),
			serverMsgID, serverMsgID, sendTime, now))
		if err == nil {
			log.ZWarn(ctx, "idempotency reservation lease expired, take over", nil,
				"key", key, "previousServerMsgID", existing.ServerMsgID, "newServerMsgID", serverMsgID)
			return taken, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, false, err
		}
	}
	return existing, false, nil
}

const idempotencyColumns = `idempotency_key, conversation_id, sender_id, client_msg_id, server_msg_id,
	send_time, seq, status, create_time, update_time`

func (m *MsgIdempotency) Get(ctx context.Context, conversationID, senderID, clientMsgID string) (*model.MsgIdempotency, error) {
	rec, err := scanRecord(m.db.conn(ctx).QueryRow(ctx,
		`select `+idempotencyColumns+` from msg_idempotency where idempotency_key=$1`,
		m.IdempotencyKey(conversationID, senderID, clientMsgID)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

func (m *MsgIdempotency) SetSeq(ctx context.Context, conversationID, senderID, clientMsgID string, seq int64) error {
	now := time.Now().UnixMilli()
	_, err := m.db.conn(ctx).Exec(ctx,
		`insert into msg_idempotency(idempotency_key, conversation_id, sender_id, client_msg_id, seq, status, create_time, update_time)
		 values($1,$2,$3,$4,$5,$6,$7,$7)
		 on conflict (idempotency_key) do update
		   set seq = excluded.seq,
		       status = case when msg_idempotency.status = 'PERSISTED' then msg_idempotency.status else excluded.status end,
		       update_time = excluded.update_time`,
		m.IdempotencyKey(conversationID, senderID, clientMsgID), conversationID, senderID, clientMsgID,
		seq, model.MsgIdempotencyStatusSeqAssigned, now)
	return err
}

func (m *MsgIdempotency) MarkPersisted(ctx context.Context, conversationID, senderID, clientMsgID string) error {
	_, err := m.db.conn(ctx).Exec(ctx,
		`update msg_idempotency set status=$2, update_time=$3 where idempotency_key=$1`,
		m.IdempotencyKey(conversationID, senderID, clientMsgID),
		model.MsgIdempotencyStatusPersisted, time.Now().UnixMilli())
	return err
}

func (m *MsgIdempotency) Release(ctx context.Context, conversationID, senderID, clientMsgID, serverMsgID string) error {
	_, err := m.db.conn(ctx).Exec(ctx,
		`delete from msg_idempotency where idempotency_key=$1 and status=$2 and server_msg_id=$3`,
		m.IdempotencyKey(conversationID, senderID, clientMsgID),
		model.MsgIdempotencyStatusReserved, serverMsgID)
	return err
}
