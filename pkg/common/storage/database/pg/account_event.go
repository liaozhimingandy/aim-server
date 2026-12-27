package pg

import (
	"context"
	"encoding/json"

	"aim/aim-server/pkg/accountnotify"
)

// AccountEventStore 是「AIM 团队」账号事件台账的 PostgreSQL 实现。
//
// 幂等语义由 im_account_event.event_id 主键保证：
// 插入成功（影响行数 1）才允许投递，冲突即代表该事件已经处理过。
// 这样即使账户中心重复回调、Worker 重启、多实例并发，也不会重复生成通知。
type AccountEventStore struct {
	db *DB
}

func NewAccountEventStore(db *DB) *AccountEventStore { return &AccountEventStore{db: db} }

// Claim 原子认领事件；返回 true 表示本次调用获得投递权。
//
// 语义：
//   - 事件不存在 → 插入 pending，认领成功；
//   - 已存在且 status = 'failed' → 允许重新认领（安全重试：上次投递确定失败，消息未落地）；
//   - 已存在且 status ∈ ('pending','sent','skipped') → 认领失败，不重复投递。
//
// 不放行 'pending' 是刻意的：进程在「认领后、投递前」崩溃会留下 pending 残留，
// 这种状态下无法判断消息是否已落地，宁可漏发一条也不能重复刷一条，由人工/巡检处理。
func (s *AccountEventStore) Claim(ctx context.Context, ev accountnotify.Event) (bool, error) {
	payload := ""
	if len(ev.Metadata) > 0 {
		if buf, err := json.Marshal(ev.Metadata); err == nil {
			payload = string(buf)
		}
	}
	risk := string(ev.Risk())
	tag, err := s.db.conn(ctx).Exec(ctx, `
		insert into im_account_event
			(event_id, event_type, user_id, account_id, device_id, source, risk_level, status, payload, occurred_at)
		values ($1, $2, $3, $4, $5, $6, $7, 'pending', $8, $9)
		on conflict (event_id) do update
		   set status = 'pending',
		       last_error = '',
		       updated_at = now()
		 where im_account_event.status = 'failed'`,
		ev.EventID, string(ev.Type), ev.UserID, ev.AccountID, ev.DeviceID,
		string(ev.Source), risk, payload, ev.OccurredAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *AccountEventStore) MarkSent(ctx context.Context, eventID, clientMsgID, serverMsgID string) error {
	_, err := s.db.conn(ctx).Exec(ctx, `
		update im_account_event
		   set status = 'sent',
		       client_msg_id = $2,
		       server_msg_id = $3,
		       last_error = '',
		       updated_at = now()
		 where event_id = $1`, eventID, clientMsgID, serverMsgID)
	return err
}

func (s *AccountEventStore) MarkFailed(ctx context.Context, eventID, reason string) error {
	_, err := s.db.conn(ctx).Exec(ctx, `
		update im_account_event
		   set status = 'failed',
		       last_error = $2,
		       updated_at = now()
		 where event_id = $1`, eventID, truncate(reason, 500))
	return err
}

func (s *AccountEventStore) MarkSkipped(ctx context.Context, eventID, reason string) error {
	_, err := s.db.conn(ctx).Exec(ctx, `
		update im_account_event
		   set status = 'skipped',
		       last_error = $2,
		       updated_at = now()
		 where event_id = $1`, eventID, truncate(reason, 500))
	return err
}

// Retryable 取出冷却 1 分钟以上的失败事件，重建为可再次投递的 Event。
//
// 冷却窗口避免「发送失败 → 立即重试 → 再次失败」的空转；只查 failed，
// 因为只有这种状态能确定消息没落地。
func (s *AccountEventStore) Retryable(ctx context.Context, limit int) ([]accountnotify.Event, error) {
	rows, err := s.db.conn(ctx).Query(ctx, `
		select event_id, event_type, user_id, account_id, device_id, source, payload, occurred_at
		  from im_account_event
		 where status = 'failed'
		   and updated_at < now() - interval '1 minute'
		 order by updated_at asc
		 limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []accountnotify.Event
	for rows.Next() {
		var (
			ev      accountnotify.Event
			typ     string
			source  string
			payload string
		)
		if err := rows.Scan(&ev.EventID, &typ, &ev.UserID, &ev.AccountID, &ev.DeviceID,
			&source, &payload, &ev.OccurredAt); err != nil {
			return nil, err
		}
		ev.Type = accountnotify.EventType(typ)
		ev.Source = accountnotify.Source(source)
		if payload != "" {
			meta := map[string]string{}
			if err := json.Unmarshal([]byte(payload), &meta); err == nil {
				ev.Metadata = meta
			}
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var _ accountnotify.Store = (*AccountEventStore)(nil)