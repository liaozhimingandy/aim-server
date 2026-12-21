package pg

import (
	"context"
	"fmt"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type FriendRequestStore struct {
	db *DB
}

func NewFriendRequest(db *DB) database.FriendRequest {
	return &FriendRequestStore{db: db}
}

const friendRequestSelectSQL = `select from_user_id, to_user_id, handle_result, req_msg, handler_user_id, handle_msg, ex, create_time, handle_time from friend_requests`

func scanFriendRequests(rs pgx.Rows) ([]*model.FriendRequest, error) {
	var out []*model.FriendRequest
	for rs.Next() {
		v := &model.FriendRequest{}
		var handleTime *time.Time
		if err := rs.Scan(&v.FromUserID, &v.ToUserID, &v.HandleResult, &v.ReqMsg, &v.HandlerUserID, &v.HandleMsg, &v.Ex, &v.CreateTime, &handleTime); err != nil {
			return nil, errs.Wrap(err)
		}
		if handleTime != nil {
			v.HandleTime = *handleTime
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (f *FriendRequestStore) Create(ctx context.Context, reqs []*model.FriendRequest) error {
	for _, v := range reqs {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		var ht any
		if !v.HandleTime.IsZero() {
			ht = v.HandleTime
		}
		if _, err := f.db.conn(ctx).Exec(ctx,
			`insert into friend_requests(from_user_id, to_user_id, handle_result, req_msg, handler_user_id, handle_msg, ex, create_time, handle_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9)
			 on conflict (from_user_id, to_user_id) do update
			   set handle_result=excluded.handle_result, req_msg=excluded.req_msg, handler_user_id=excluded.handler_user_id,
			       handle_msg=excluded.handle_msg, ex=excluded.ex, create_time=excluded.create_time, handle_time=excluded.handle_time`,
			v.FromUserID, v.ToUserID, v.HandleResult, v.ReqMsg, v.HandlerUserID, v.HandleMsg, v.Ex, ct, ht); err != nil {
			return errs.Wrap(err)
		}
	}
	return nil
}

func (f *FriendRequestStore) Delete(ctx context.Context, fromUserID, toUserID string) error {
	_, err := f.db.conn(ctx).Exec(ctx, `delete from friend_requests where from_user_id=$1 and to_user_id=$2`, fromUserID, toUserID)
	return errs.Wrap(err)
}

var friendRequestColumns = map[string]bool{
	"handle_result": true, "req_msg": true, "handler_user_id": true, "handle_msg": true, "handle_time": true, "ex": true,
	// 重新发起好友申请时 controller 会把 create_time 刷新为当前时间（与 Create 的 on conflict 分支保持一致），
	// 之前漏了这个列导致重复申请直接报 unsupported column: create_time。
	"create_time": true,
}

func (f *FriendRequestStore) UpdateByMap(ctx context.Context, formUserID, toUserID string, args map[string]any) error {
	if len(args) == 0 {
		return nil
	}
	sets, vals, err := buildSet(args, friendRequestColumns)
	if err != nil {
		return err
	}
	vals = append(vals, formUserID, toUserID)
	_, err = f.db.conn(ctx).Exec(ctx, fmt.Sprintf("update friend_requests set %s where from_user_id=$%d and to_user_id=$%d",
		joinSets(sets), len(vals)-1, len(vals)), vals...)
	return errs.Wrap(err)
}

func (f *FriendRequestStore) Update(ctx context.Context, req *model.FriendRequest) error {
	updater := map[string]any{}
	if req.HandleResult != 0 {
		updater["handle_result"] = req.HandleResult
	}
	if req.ReqMsg != "" {
		updater["req_msg"] = req.ReqMsg
	}
	if req.HandlerUserID != "" {
		updater["handler_user_id"] = req.HandlerUserID
	}
	if req.HandleMsg != "" {
		updater["handle_msg"] = req.HandleMsg
	}
	if !req.HandleTime.IsZero() {
		updater["handle_time"] = req.HandleTime
	}
	if req.Ex != "" {
		updater["ex"] = req.Ex
	}
	return f.UpdateByMap(ctx, req.FromUserID, req.ToUserID, updater)
}

func (f *FriendRequestStore) Find(ctx context.Context, fromUserID, toUserID string) (*model.FriendRequest, error) {
	var (
		v          model.FriendRequest
		handleTime *time.Time
	)
	err := f.db.conn(ctx).QueryRow(ctx, friendRequestSelectSQL+` where from_user_id=$1 and to_user_id=$2`, fromUserID, toUserID).
		Scan(&v.FromUserID, &v.ToUserID, &v.HandleResult, &v.ReqMsg, &v.HandlerUserID, &v.HandleMsg, &v.Ex, &v.CreateTime, &handleTime)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if handleTime != nil {
		v.HandleTime = *handleTime
	}
	return &v, nil
}

func (f *FriendRequestStore) Take(ctx context.Context, fromUserID, toUserID string) (*model.FriendRequest, error) {
	return f.Find(ctx, fromUserID, toUserID)
}

func (f *FriendRequestStore) page(ctx context.Context, column, userID string, handleResults []int, p pagination.Pagination) (int64, []*model.FriendRequest, error) {
	where := fmt.Sprintf("%s=$1", column)
	args := []any{userID}
	if len(handleResults) > 0 {
		args = append(args, handleResults)
		where += fmt.Sprintf(" and handle_result = any($%d)", len(args))
	}
	var total int64
	if err := f.db.conn(ctx).QueryRow(ctx, `select count(*) from friend_requests where `+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := f.db.conn(ctx).Query(ctx, friendRequestSelectSQL+` where `+where+
		fmt.Sprintf(" order by create_time desc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanFriendRequests(rs)
	return total, list, err
}

func (f *FriendRequestStore) FindToUserID(ctx context.Context, toUserID string, handleResults []int, p pagination.Pagination) (int64, []*model.FriendRequest, error) {
	return f.page(ctx, "to_user_id", toUserID, handleResults, p)
}

func (f *FriendRequestStore) FindFromUserID(ctx context.Context, fromUserID string, handleResults []int, p pagination.Pagination) (int64, []*model.FriendRequest, error) {
	return f.page(ctx, "from_user_id", fromUserID, handleResults, p)
}

func (f *FriendRequestStore) FindBothFriendRequests(ctx context.Context, fromUserID, toUserID string) ([]*model.FriendRequest, error) {
	rs, err := f.db.conn(ctx).Query(ctx, friendRequestSelectSQL+
		` where (from_user_id=$1 and to_user_id=$2) or (from_user_id=$2 and to_user_id=$1)`, fromUserID, toUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanFriendRequests(rs)
}

func (f *FriendRequestStore) GetUnhandledCount(ctx context.Context, userID string, ts int64) (int64, error) {
	var total int64
	var err error
	if ts == 0 {
		err = f.db.conn(ctx).QueryRow(ctx, `select count(*) from friend_requests where to_user_id=$1 and handle_result=0`, userID).Scan(&total)
	} else {
		err = f.db.conn(ctx).QueryRow(ctx,
			`select count(*) from friend_requests where to_user_id=$1 and handle_result=0 and create_time > $2`,
			userID, time.UnixMilli(ts)).Scan(&total)
	}
	return total, errs.Wrap(err)
}
