package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/errs"
)

// Ephemeral 是 database.Ephemeral 的 PostgreSQL 实现。
//
// 关键设计：
//   - 生命周期行与消息行不共享事务（消息落库走 msgtransfer 的文档式 upsert），
//     但 ex 里已经带了不可变快照，因此 im_message_lifecycle 属于「可重建索引」；
//     进程崩溃导致的缺行由 ReconcileLifecycles 补齐。
//   - 到期领取用 for update skip locked，多实例并发不会重复处理同一条消息。
type Ephemeral struct {
	db  *DB
	now func() time.Time
}

func NewEphemeral(db *DB) database.Ephemeral {
	return &Ephemeral{db: db, now: time.Now}
}

// NewEphemeralWithClock 供测试注入时钟，禁止在生产代码里改系统时间。
func NewEphemeralWithClock(db *DB, now func() time.Time) database.Ephemeral {
	return &Ephemeral{db: db, now: now}
}

func (e *Ephemeral) GetPolicy(ctx context.Context, conversationID string) (*model.LifecyclePolicy, error) {
	var p model.LifecyclePolicy
	err := e.db.conn(ctx).QueryRow(ctx,
		`select conversation_id, mode, duration_seconds, policy_version, updated_by, updated_at
		   from im_conversation_lifecycle_policy where conversation_id=$1`, conversationID).
		Scan(&p.ConversationID, &p.Mode, &p.DurationSeconds, &p.PolicyVersion, &p.UpdatedBy, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return &model.LifecyclePolicy{
			ConversationID: conversationID,
			Mode:           model.LifecycleModeNone,
			UpdatedAt:      e.now().UTC(),
		}, nil
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &p, nil
}

func (e *Ephemeral) SetPolicy(ctx context.Context, conversationID, mode string, durationSeconds int32, updatedBy string) (*model.LifecyclePolicy, error) {
	var p model.LifecyclePolicy
	err := e.db.conn(ctx).QueryRow(ctx,
		`insert into im_conversation_lifecycle_policy
		        (conversation_id, mode, duration_seconds, policy_version, updated_by, updated_at)
		 values ($1, $2, $3, 1, $4, now())
		 on conflict (conversation_id) do update
		    set mode=excluded.mode,
		        duration_seconds=excluded.duration_seconds,
		        policy_version=im_conversation_lifecycle_policy.policy_version+1,
		        updated_by=excluded.updated_by,
		        updated_at=now()
		 returning conversation_id, mode, duration_seconds, policy_version, updated_by, updated_at`,
		conversationID, mode, durationSeconds, updatedBy).
		Scan(&p.ConversationID, &p.Mode, &p.DurationSeconds, &p.PolicyVersion, &p.UpdatedBy, &p.UpdatedAt)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &p, nil
}

func (e *Ephemeral) CreateLifecycle(ctx context.Context, rec *model.LifecycleRecord) error {
	if rec == nil || rec.MessageID == "" {
		return errs.ErrArgs.WrapMsg("lifecycle record is empty")
	}
	if rec.Status == "" {
		rec.Status = model.LifecycleStatusActive
	}
	_, err := e.db.conn(ctx).Exec(ctx,
		`insert into im_message_lifecycle
		        (message_id, conversation_id, seq, mode, duration_seconds, policy_version,
		         view_once, status, read_at, expire_at, expired_at, content_purged, created_at, updated_at)
		 values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,null,false,$11,$11)
		 on conflict (message_id) do nothing`,
		rec.MessageID, rec.ConversationID, rec.Seq, rec.Mode, rec.DurationSeconds, rec.PolicyVersion,
		rec.ViewOnce, rec.Status, rec.ReadAt, rec.ExpireAt, e.now().UTC())
	if err != nil {
		return errs.Wrap(err)
	}
	return nil
}

const lifecycleColumns = `message_id, conversation_id, seq, mode, duration_seconds, policy_version,
	view_once, status, read_at, expire_at, expired_at, content_purged`

func scanLifecycle(row pgx.Row) (*model.LifecycleRecord, error) {
	var r model.LifecycleRecord
	if err := row.Scan(&r.MessageID, &r.ConversationID, &r.Seq, &r.Mode, &r.DurationSeconds,
		&r.PolicyVersion, &r.ViewOnce, &r.Status, &r.ReadAt, &r.ExpireAt, &r.ExpiredAt, &r.ContentPurged); err != nil {
		return nil, err
	}
	return &r, nil
}

func (e *Ephemeral) GetLifecycle(ctx context.Context, messageID string) (*model.LifecycleRecord, error) {
	row := e.db.conn(ctx).QueryRow(ctx,
		`select `+lifecycleColumns+` from im_message_lifecycle where message_id=$1`, messageID)
	rec, err := scanLifecycle(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return rec, nil
}

func (e *Ephemeral) GetLifecycleByMessageIDs(ctx context.Context, messageIDs []string) (map[string]*model.LifecycleRecord, error) {
	out := make(map[string]*model.LifecycleRecord, len(messageIDs))
	if len(messageIDs) == 0 {
		return out, nil
	}
	rows, err := e.db.conn(ctx).Query(ctx,
		`select `+lifecycleColumns+` from im_message_lifecycle where message_id = any($1)`, messageIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rows.Close()
	for rows.Next() {
		rec, err := scanLifecycle(rows)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		out[rec.MessageID] = rec
	}
	if err := rows.Err(); err != nil {
		return nil, errs.Wrap(err)
	}
	return out, nil
}

func (e *Ephemeral) MarkReadSingle(ctx context.Context, messageID string, readAt, expireAt time.Time) (*model.LifecycleRecord, bool, error) {
	row := e.db.conn(ctx).QueryRow(ctx,
		`update im_message_lifecycle
		    set read_at=$2, expire_at=$3, updated_at=now()
		  where message_id=$1 and read_at is null and status='active'
		 returning `+lifecycleColumns+`, true`,
		messageID, readAt.UTC(), expireAt.UTC())
	rec, err := scanLifecycleWithFlag(row)
	if err == nil {
		return rec.rec, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, errs.Wrap(err)
	}
	// 已经读过（或已过期）：返回当前状态，firstRead=false，客户端据此沿用同一个 expire_at。
	cur, gerr := e.GetLifecycle(ctx, messageID)
	if gerr != nil {
		return nil, false, gerr
	}
	return cur, false, nil
}

func scanLifecycleWithFlag(row pgx.Row) (lifecycleWithFlag, error) {
	var r model.LifecycleRecord
	var flag bool
	err := row.Scan(&r.MessageID, &r.ConversationID, &r.Seq, &r.Mode, &r.DurationSeconds,
		&r.PolicyVersion, &r.ViewOnce, &r.Status, &r.ReadAt, &r.ExpireAt, &r.ExpiredAt, &r.ContentPurged, &flag)
	return lifecycleWithFlag{rec: &r}, err
}

type lifecycleWithFlag struct {
	rec *model.LifecycleRecord
}

func (e *Ephemeral) MarkReadReceipt(ctx context.Context, messageID, conversationID, userID string, readAt, expireAt time.Time) (bool, error) {
	tag, err := e.db.conn(ctx).Exec(ctx,
		`insert into im_message_lifecycle_receipt (message_id, conversation_id, user_id, read_at, expire_at)
		 values ($1,$2,$3,$4,$5)
		 on conflict (message_id, user_id) do nothing`,
		messageID, conversationID, userID, readAt.UTC(), expireAt.UTC())
	if err != nil {
		return false, errs.Wrap(err)
	}
	return tag.RowsAffected() > 0, nil
}

func (e *Ephemeral) ClaimDueLifecycles(ctx context.Context, limit int, now time.Time) ([]*model.LifecycleRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := e.db.conn(ctx).Query(ctx,
		`update im_message_lifecycle l
		    set status='expired', expired_at=$1, updated_at=now()
		  where l.message_id in (
		        select message_id from im_message_lifecycle
		         where status='active' and expire_at is not null and expire_at <= $1
		         order by expire_at
		         limit $2
		         for update skip locked)
		 returning `+prefixedLifecycleColumns, now.UTC(), limit)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rows.Close()
	var out []*model.LifecycleRecord
	for rows.Next() {
		rec, err := scanLifecycle(rows)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, rec)
	}
	return out, errs.Wrap(rows.Err())
}

// prefixedLifecycleColumns 用于 update ... returning，要求列名带表别名前缀。
const prefixedLifecycleColumns = `l.message_id, l.conversation_id, l.seq, l.mode, l.duration_seconds,
	l.policy_version, l.view_once, l.status, l.read_at, l.expire_at, l.expired_at, l.content_purged`

func (e *Ephemeral) ClaimDueGroupReceipts(ctx context.Context, limit int, now time.Time) ([]*model.LifecycleRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	// 先把到期的成员记录标记掉，再挑出「所有成员都已到期」的消息。
	if _, err := e.db.conn(ctx).Exec(ctx,
		`update im_message_lifecycle_receipt
		    set expired_at=$1
		  where expired_at is null and expire_at <= $1`, now.UTC()); err != nil {
		return nil, errs.Wrap(err)
	}
	rows, err := e.db.conn(ctx).Query(ctx,
		`update im_message_lifecycle l
		    set status='expired', expired_at=$1, updated_at=now()
		  where l.status='active' and l.mode='after_read' and l.expire_at is null
		    and exists (select 1 from im_message_lifecycle_receipt r where r.message_id=l.message_id)
		    and not exists (select 1 from im_message_lifecycle_receipt r
		                     where r.message_id=l.message_id and r.expired_at is null)
		    and l.message_id in (select message_id from im_message_lifecycle
		                          where status='active' and mode='after_read' and expire_at is null
		                          limit $2 for update skip locked)
		 returning `+prefixedLifecycleColumns, now.UTC(), limit)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rows.Close()
	var out []*model.LifecycleRecord
	for rows.Next() {
		rec, err := scanLifecycle(rows)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, rec)
	}
	return out, errs.Wrap(rows.Err())
}

// PurgeMessageContent 清除正文与敏感扩展。
// 注意：只清 im_message 的 content/ex，消息行、seq、content_type 全部保留，
// 这样历史分页、seq 游标、撤回合成都不受影响。
func (e *Ephemeral) PurgeMessageContent(ctx context.Context, messageID string, now time.Time) error {
	_, err := e.db.conn(ctx).Exec(ctx,
		`update im_message
		    set content = '{}',
		        ex = coalesce(nullif(ex,''),'{}'),
		        attached_info = '',
		        offline_push = null,
		        at_user_id_list = '{}',
		        options = coalesce(options,'{}'::jsonb)
		  where server_msg_id = $1`, messageID)
	if err != nil {
		return errs.Wrap(err)
	}
	// ex 只保留生命周期快照，其余扩展键（可能含敏感信息）一并清掉。
	_, err = e.db.conn(ctx).Exec(ctx,
		`update im_message
		    set ex = jsonb_build_object('lifecycle', (ex::jsonb) -> 'lifecycle')::text
		  where server_msg_id = $1 and ex is not null and ex <> '' and ex like '%"lifecycle"%'`, messageID)
	if err != nil {
		return errs.Wrap(err)
	}
	_, err = e.db.conn(ctx).Exec(ctx,
		`update im_message set ex='' where server_msg_id=$1 and ex is not null and ex not like '%"lifecycle"%'`, messageID)
	if err != nil {
		return errs.Wrap(err)
	}
	// 一次性查看的保险箱正文一起清掉：过期后即使再请求打开也不能拿到内容。
	_, err = e.db.conn(ctx).Exec(ctx,
		`delete from im_view_once_payload where message_id=$1`, messageID)
	return errs.Wrap(err)
}

func (e *Ephemeral) MarkPurged(ctx context.Context, messageID string, now time.Time) error {
	_, err := e.db.conn(ctx).Exec(ctx,
		`update im_message_lifecycle
		    set status='purged', content_purged=true, expired_at=coalesce(expired_at,$2), updated_at=now()
		  where message_id=$1`, messageID, now.UTC())
	return errs.Wrap(err)
}

func (e *Ephemeral) OpenViewOnce(ctx context.Context, messageID, conversationID, userID string, now time.Time, ttl time.Duration) (*database.ViewOnceRecord, bool, error) {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	var (
		rec database.ViewOnceRecord
	)
	err := e.db.conn(ctx).QueryRow(ctx,
		`insert into im_media_view_once (message_id, conversation_id, user_id, opened_at, expires_at, access_status)
		 values ($1,$2,$3,$4,$5,'opened')
		 on conflict (message_id, user_id) do nothing
		 returning message_id, conversation_id, user_id, opened_at, expires_at, access_status`,
		messageID, conversationID, userID, now.UTC(), now.Add(ttl).UTC()).
		Scan(&rec.MessageID, &rec.ConversationID, &rec.UserID, &rec.OpenedAt, &rec.ExpiresAt, &rec.AccessStatus)
	if err == nil {
		return &rec, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, errs.Wrap(err)
	}
	// 已经打开过：把已有记录返回，调用方据此拒绝再次授权。
	row := e.db.conn(ctx).QueryRow(ctx,
		`select message_id, conversation_id, user_id, opened_at, expires_at, access_status, revoked_at
		   from im_media_view_once where message_id=$1 and user_id=$2`, messageID, userID)
	if serr := row.Scan(&rec.MessageID, &rec.ConversationID, &rec.UserID, &rec.OpenedAt,
		&rec.ExpiresAt, &rec.AccessStatus, &rec.RevokedAt); serr != nil {
		return nil, false, errs.Wrap(serr)
	}
	if rec.AccessStatus != "opened" {
		return &rec, false, nil
	}
	return &rec, false, nil
}

func (e *Ephemeral) GetViewOnce(ctx context.Context, messageID string) ([]*database.ViewOnceRecord, error) {
	rows, err := e.db.conn(ctx).Query(ctx,
		`select message_id, conversation_id, user_id, opened_at, expires_at, access_status, revoked_at
		   from im_media_view_once where message_id=$1 order by opened_at`, messageID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rows.Close()
	var out []*database.ViewOnceRecord
	for rows.Next() {
		var r database.ViewOnceRecord
		if err := rows.Scan(&r.MessageID, &r.ConversationID, &r.UserID, &r.OpenedAt, &r.ExpiresAt,
			&r.AccessStatus, &r.RevokedAt); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, &r)
	}
	return out, errs.Wrap(rows.Err())
}

// ReconcileLifecycles 从 im_message.ex 补齐缺失的生命周期行。
// 只扫最近的窗口（since 之后创建的消息），避免全表扫描。
func (e *Ephemeral) ReconcileLifecycles(ctx context.Context, since time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 500
	}
	tag, err := e.db.conn(ctx).Exec(ctx,
		`insert into im_message_lifecycle
		        (message_id, conversation_id, seq, mode, duration_seconds, policy_version,
		         view_once, status, read_at, expire_at, expired_at, content_purged, created_at, updated_at)
		 select m.server_msg_id,
		        m.conversation_id,
		        m.seq,
		        coalesce(m.ex::jsonb -> 'lifecycle' ->> 'mode', 'none'),
		        coalesce((m.ex::jsonb -> 'lifecycle' ->> 'duration_seconds')::int, 0),
		        coalesce((m.ex::jsonb -> 'lifecycle' ->> 'policy_version')::int, 0),
		        coalesce((m.ex::jsonb -> 'lifecycle' ->> 'view_once')::boolean, false),
		        coalesce(m.ex::jsonb -> 'lifecycle' ->> 'status', 'active'),
		        (m.ex::jsonb -> 'lifecycle' ->> 'read_at')::timestamptz,
		        (m.ex::jsonb -> 'lifecycle' ->> 'expire_at')::timestamptz,
		        null, false, now(), now()
		   from im_message m
		  where m.ex like '%"lifecycle"%'
		    and m.send_time >= $1
		    and not exists (select 1 from im_message_lifecycle l where l.message_id = m.server_msg_id)
		  limit $2`, since.UnixMilli(), limit)
	if err != nil {
		return 0, errs.Wrap(err)
	}
	return int(tag.RowsAffected()), nil
}

func (e *Ephemeral) StashViewOncePayload(ctx context.Context, messageID, content string) error {
	_, err := e.db.conn(ctx).Exec(ctx,
		`insert into im_view_once_payload (message_id, content) values ($1,$2)
		 on conflict (message_id) do nothing`, messageID, content)
	return errs.Wrap(err)
}

func (e *Ephemeral) LoadViewOncePayload(ctx context.Context, messageID string) (string, error) {
	var content string
	err := e.db.conn(ctx).QueryRow(ctx,
		`select content from im_view_once_payload where message_id=$1`, messageID).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errs.Wrap(err)
	}
	return content, nil
}

// GetMessageSender 返回发送者与会话，用于一次性查看的两个前置校验：
//  1. 发送方本人不应消耗自己的「一次性」额度；
//  2. 请求里的 conversation_id 必须真的是这条消息所属的会话（防跨会话越权）。
func (e *Ephemeral) GetMessageSender(ctx context.Context, messageID string) (string, string, error) {
	var senderID, conversationID string
	err := e.db.conn(ctx).QueryRow(ctx,
		`select sender_id, conversation_id from im_message where server_msg_id=$1`, messageID).
		Scan(&senderID, &conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	return senderID, conversationID, nil
}
