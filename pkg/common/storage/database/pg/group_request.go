package pg

import (
	"context"
	"fmt"
	"time"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type GroupRequestStore struct {
	db *DB
}

func NewGroupRequest(db *DB) database.GroupRequest {
	return &GroupRequestStore{db: db}
}

const groupRequestSelectSQL = `select user_id, group_id, handle_result, req_msg, handled_msg, handle_user_id,
 join_source, inviter_user_id, ex, req_time, handled_time from group_requests`

func scanGroupRequests(rs pgx.Rows) ([]*model.GroupRequest, error) {
	var out []*model.GroupRequest
	for rs.Next() {
		v := &model.GroupRequest{}
		var handledTime *time.Time
		if err := rs.Scan(&v.UserID, &v.GroupID, &v.HandleResult, &v.ReqMsg, &v.HandledMsg, &v.HandleUserID,
			&v.JoinSource, &v.InviterUserID, &v.Ex, &v.ReqTime, &handledTime); err != nil {
			return nil, errs.Wrap(err)
		}
		if handledTime != nil {
			v.HandledTime = *handledTime
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (g *GroupRequestStore) Create(ctx context.Context, reqs []*model.GroupRequest) error {
	for _, v := range reqs {
		rt := v.ReqTime
		if rt.IsZero() {
			rt = time.Now()
		}
		var htime any
		if !v.HandledTime.IsZero() {
			htime = v.HandledTime
		}
		if _, err := g.db.conn(ctx).Exec(ctx,
			`insert into group_requests(user_id, group_id, handle_result, req_msg, handled_msg, handle_user_id,
			 join_source, inviter_user_id, ex, req_time, handled_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			 on conflict (group_id, user_id) do update
			   set handle_result=excluded.handle_result, req_msg=excluded.req_msg, handled_msg=excluded.handled_msg,
			       handle_user_id=excluded.handle_user_id, join_source=excluded.join_source, inviter_user_id=excluded.inviter_user_id,
			       ex=excluded.ex, req_time=excluded.req_time, handled_time=excluded.handled_time`,
			v.UserID, v.GroupID, v.HandleResult, v.ReqMsg, v.HandledMsg, v.HandleUserID,
			v.JoinSource, v.InviterUserID, v.Ex, rt, htime); err != nil {
			return errs.Wrap(err)
		}
	}
	return nil
}

func (g *GroupRequestStore) Delete(ctx context.Context, groupID, userID string) error {
	_, err := g.db.conn(ctx).Exec(ctx, `delete from group_requests where group_id=$1 and user_id=$2`, groupID, userID)
	return errs.Wrap(err)
}

func (g *GroupRequestStore) UpdateHandler(ctx context.Context, groupID, userID, handledMsg string, handleResult int32) error {
	_, err := g.db.conn(ctx).Exec(ctx,
		`update group_requests set handled_msg=$3, handle_result=$4, handled_time=$5 where group_id=$1 and user_id=$2`,
		groupID, userID, handledMsg, handleResult, time.Now())
	return errs.Wrap(err)
}

func (g *GroupRequestStore) Take(ctx context.Context, groupID, userID string) (*model.GroupRequest, error) {
	rs, err := g.db.conn(ctx).Query(ctx, groupRequestSelectSQL+` where group_id=$1 and user_id=$2`, groupID, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanGroupRequests(rs)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	return list[0], nil
}

func (g *GroupRequestStore) FindGroupRequests(ctx context.Context, groupID string, userIDs []string) ([]*model.GroupRequest, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rs, err := g.db.conn(ctx).Query(ctx, groupRequestSelectSQL+` where group_id=$1 and user_id = any($2)`, groupID, userIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanGroupRequests(rs)
}

func (g *GroupRequestStore) Page(ctx context.Context, userID string, groupIDs []string, handleResults []int, p pagination.Pagination) (int64, []*model.GroupRequest, error) {
	where := `user_id=$1`
	args := []any{userID}
	if len(groupIDs) > 0 {
		args = append(args, groupIDs)
		where += fmt.Sprintf(" and group_id = any($%d)", len(args))
	}
	if len(handleResults) > 0 {
		args = append(args, handleResults)
		where += fmt.Sprintf(" and handle_result = any($%d)", len(args))
	}
	return g.page(ctx, where, args, p)
}

func (g *GroupRequestStore) PageGroup(ctx context.Context, groupIDs []string, handleResults []int, p pagination.Pagination) (int64, []*model.GroupRequest, error) {
	if len(groupIDs) == 0 {
		return 0, nil, nil
	}
	where := `group_id = any($1)`
	args := []any{groupIDs}
	if len(handleResults) > 0 {
		args = append(args, handleResults)
		where += fmt.Sprintf(" and handle_result = any($%d)", len(args))
	}
	return g.page(ctx, where, args, p)
}

func (g *GroupRequestStore) page(ctx context.Context, where string, args []any, p pagination.Pagination) (int64, []*model.GroupRequest, error) {
	var total int64
	if err := g.db.conn(ctx).QueryRow(ctx, `select count(*) from group_requests where `+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := g.db.conn(ctx).Query(ctx, groupRequestSelectSQL+` where `+where+
		fmt.Sprintf(" order by req_time desc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanGroupRequests(rs)
	return total, list, err
}

func (g *GroupRequestStore) GetUnhandledCount(ctx context.Context, groupIDs []string, ts int64) (int64, error) {
	var total int64
	var err error
	if len(groupIDs) == 0 {
		return 0, nil
	}
	if ts == 0 {
		err = g.db.conn(ctx).QueryRow(ctx, `select count(*) from group_requests where group_id = any($1) and handle_result=0`, groupIDs).Scan(&total)
	} else {
		err = g.db.conn(ctx).QueryRow(ctx,
			`select count(*) from group_requests where group_id = any($1) and handle_result=0 and req_time > $2`,
			groupIDs, time.UnixMilli(ts)).Scan(&total)
	}
	return total, errs.Wrap(err)
}
