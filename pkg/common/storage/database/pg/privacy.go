package pg

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type PrivacyStore struct {
	db *DB
}

func NewPrivacy(db *DB) database.Privacy {
	return &PrivacyStore{db: db}
}

func (p *PrivacyStore) GetPolicy(ctx context.Context, userID string, defaultPolicy int32) (int32, error) {
	var policy int32
	err := p.db.conn(ctx).QueryRow(ctx,
		`select stranger_msg_policy from user_privacy_settings where user_id=$1`, userID).Scan(&policy)
	if err != nil {
		if err == pgx.ErrNoRows {
			return defaultPolicy, nil
		}
		return 0, errs.Wrap(err)
	}
	return policy, nil
}

func (p *PrivacyStore) SetPolicy(ctx context.Context, userID string, policy int32) error {
	_, err := p.db.conn(ctx).Exec(ctx,
		`insert into user_privacy_settings(user_id, stranger_msg_policy, create_time, update_time)
		 values($1,$2,now(),now())
		 on conflict (user_id) do update set stranger_msg_policy=excluded.stranger_msg_policy, update_time=now()`,
		userID, policy)
	return errs.Wrap(err)
}

const strangerRequestSelectSQL = `select from_user_id, to_user_id, status, msg_count, create_time, update_time
	from stranger_msg_requests`

func scanStrangerRequests(rs pgx.Rows) ([]*model.StrangerMsgRequest, error) {
	var out []*model.StrangerMsgRequest
	for rs.Next() {
		v := &model.StrangerMsgRequest{}
		if err := rs.Scan(&v.FromUserID, &v.ToUserID, &v.Status, &v.MsgCount, &v.CreateTime, &v.UpdateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (p *PrivacyStore) GetRequest(ctx context.Context, fromUserID, toUserID string) (*model.StrangerMsgRequest, error) {
	rs, err := p.db.conn(ctx).Query(ctx,
		strangerRequestSelectSQL+` where from_user_id=$1 and to_user_id=$2`, fromUserID, toUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanStrangerRequests(rs)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], nil
}

func (p *PrivacyStore) ListRequests(ctx context.Context, userID string, statuses []int32) ([]*model.StrangerMsgRequest, error) {
	if len(statuses) == 0 {
		rs, err := p.db.conn(ctx).Query(ctx,
			strangerRequestSelectSQL+` where to_user_id=$1 order by update_time desc`, userID)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		defer rs.Close()
		return scanStrangerRequests(rs)
	}
	rs, err := p.db.conn(ctx).Query(ctx,
		strangerRequestSelectSQL+` where to_user_id=$1 and status = any($2) order by update_time desc`,
		userID, statuses)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrangerRequests(rs)
}

func (p *PrivacyStore) SetRequestStatus(ctx context.Context, fromUserID, toUserID string, status int32) error {
	now := time.Now()
	_, err := p.db.conn(ctx).Exec(ctx,
		`insert into stranger_msg_requests(from_user_id, to_user_id, status, msg_count, create_time, update_time)
		 values($1,$2,$3,0,$4,$4)
		 on conflict (from_user_id, to_user_id) do update set status=excluded.status, update_time=excluded.update_time`,
		fromUserID, toUserID, status, now)
	return errs.Wrap(err)
}

func (p *PrivacyStore) TryConsumeRequest(ctx context.Context, fromUserID, toUserID string, maxCount int32) (bool, *model.StrangerMsgRequest, error) {
	var (
		status   int32
		msgCount int32
	)
	err := p.db.conn(ctx).QueryRow(ctx,
		`insert into stranger_msg_requests(from_user_id, to_user_id, status, msg_count, create_time, update_time)
		 values($1,$2,$3,1,now(),now())
		 on conflict (from_user_id, to_user_id) do update
		 set msg_count = stranger_msg_requests.msg_count + 1, update_time = now()
		 where stranger_msg_requests.status = $3 and stranger_msg_requests.msg_count < $4
		 returning status, msg_count`,
		fromUserID, toUserID, constant.StrangerMsgRequestPending, maxCount).Scan(&status, &msgCount)
	if err == nil {
		return true, &model.StrangerMsgRequest{
			FromUserID: fromUserID, ToUserID: toUserID, Status: status, MsgCount: msgCount,
		}, nil
	}
	if err != pgx.ErrNoRows {
		return false, nil, errs.Wrap(err)
	}
	// 额度已用尽或状态不是 pending：回读当前状态给调用方判断。
	current, gerr := p.GetRequest(ctx, fromUserID, toUserID)
	if gerr != nil {
		return false, nil, gerr
	}
	return false, current, nil
}