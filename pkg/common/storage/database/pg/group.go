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

type GroupStore struct {
	db *DB
}

func NewGroup(db *DB) database.Group {
	return &GroupStore{db: db}
}

const groupSelectSQL = `select group_id, group_name, notification, introduction, face_url, ex, status, creator_user_id,
 group_type, need_verification, look_member_info, apply_member_friend, notification_user_id, notification_update_time, create_time
 from im_group`

func scanGroups(rs pgx.Rows) ([]*model.Group, error) {
	var out []*model.Group
	for rs.Next() {
		v := &model.Group{}
		var notifTime *time.Time
		if err := rs.Scan(&v.GroupID, &v.GroupName, &v.Notification, &v.Introduction, &v.FaceURL, &v.Ex, &v.Status,
			&v.CreatorUserID, &v.GroupType, &v.NeedVerification, &v.LookMemberInfo, &v.ApplyMemberFriend,
			&v.NotificationUserID, &notifTime, &v.CreateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		if notifTime != nil {
			v.NotificationUpdateTime = *notifTime
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (g *GroupStore) Create(ctx context.Context, groups []*model.Group) error {
	if len(groups) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range groups {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		var notifTime any
		if !v.NotificationUpdateTime.IsZero() {
			notifTime = v.NotificationUpdateTime
		}
		batch.Queue(
			`insert into im_group(group_id, group_name, notification, introduction, face_url, ex, status, creator_user_id,
			 group_type, need_verification, look_member_info, apply_member_friend, notification_user_id, notification_update_time, create_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) on conflict (group_id) do nothing`,
			v.GroupID, v.GroupName, v.Notification, v.Introduction, v.FaceURL, v.Ex, v.Status, v.CreatorUserID,
			v.GroupType, v.NeedVerification, v.LookMemberInfo, v.ApplyMemberFriend, v.NotificationUserID, notifTime, ct)
	}
	return execBatch(ctx, g.db.conn(ctx), batch)
}

var groupColumns = map[string]bool{
	"group_name": true, "notification": true, "introduction": true, "face_url": true, "ex": true, "status": true,
	"creator_user_id": true, "group_type": true, "need_verification": true, "look_member_info": true,
	"apply_member_friend": true, "notification_user_id": true, "notification_update_time": true,
}

func (g *GroupStore) UpdateMap(ctx context.Context, groupID string, args map[string]any) error {
	if len(args) == 0 {
		return nil
	}
	sets, vals, err := buildSet(args, groupColumns)
	if err != nil {
		return err
	}
	vals = append(vals, groupID)
	_, err = g.db.conn(ctx).Exec(ctx, fmt.Sprintf("update im_group set %s where group_id=$%d", joinSets(sets), len(vals)), vals...)
	return errs.Wrap(err)
}

func (g *GroupStore) UpdateStatus(ctx context.Context, groupID string, status int32) error {
	_, err := g.db.conn(ctx).Exec(ctx, `update im_group set status=$2 where group_id=$1`, groupID, status)
	return errs.Wrap(err)
}

// MarkDismissed 记录群解散的软删除信息，并把 group_id 写入退役台账（幂等）。
//
// 幂等性：deleted_at 只写一次；退役台账用 on conflict do nothing，
// 重复解散（管理员/群主同时点）不会报错也不会产生重复记录。
func (g *GroupStore) MarkDismissed(ctx context.Context, groupID string, opUserID string) error {
	conn := g.db.conn(ctx)
	if _, err := conn.Exec(ctx,
		`update im_group
		    set deleted_at = coalesce(deleted_at, now()),
		        deleted_by = case when deleted_by = '' then $2 else deleted_by end,
		        delete_reason = case when delete_reason = '' then 'dismissed' else delete_reason end
		  where group_id = $1`, groupID, opUserID); err != nil {
		return errs.Wrap(err)
	}
	if _, err := conn.Exec(ctx,
		`insert into im_group_id_retired (group_id, group_name, owner_user_id, reason)
		 select group_id, group_name, creator_user_id, 'dismissed' from im_group where group_id = $1
		 on conflict (group_id) do nothing`, groupID); err != nil {
		return errs.Wrap(err)
	}
	return nil
}

func (g *GroupStore) Find(ctx context.Context, groupIDs []string) ([]*model.Group, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	rs, err := g.db.conn(ctx).Query(ctx, groupSelectSQL+` where group_id = any($1)`, groupIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanGroups(rs)
}

func (g *GroupStore) Take(ctx context.Context, groupID string) (*model.Group, error) {
	var (
		v         model.Group
		notifTime *time.Time
	)
	err := g.db.conn(ctx).QueryRow(ctx, groupSelectSQL+` where group_id=$1`, groupID).
		Scan(&v.GroupID, &v.GroupName, &v.Notification, &v.Introduction, &v.FaceURL, &v.Ex, &v.Status,
			&v.CreatorUserID, &v.GroupType, &v.NeedVerification, &v.LookMemberInfo, &v.ApplyMemberFriend,
			&v.NotificationUserID, &notifTime, &v.CreateTime)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if notifTime != nil {
		v.NotificationUpdateTime = *notifTime
	}
	return &v, nil
}

func (g *GroupStore) Search(ctx context.Context, keyword string, p pagination.Pagination) (int64, []*model.Group, error) {
	var total int64
	if err := g.db.conn(ctx).QueryRow(ctx, `select count(*) from im_group where group_id ilike $1`, "%"+keyword+"%").Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	groups, err := g.findPage(ctx, `group_id ilike $1`, []any{"%" + keyword + "%"}, p)
	return total, groups, err
}

func (g *GroupStore) findPage(ctx context.Context, where string, args []any, p pagination.Pagination) ([]*model.Group, error) {
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := g.db.conn(ctx).Query(ctx, groupSelectSQL+` where `+where+
		fmt.Sprintf(" order by create_time desc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanGroups(rs)
}

func (g *GroupStore) CountTotal(ctx context.Context, before *time.Time) (int64, error) {
	var total int64
	var err error
	if before == nil {
		err = g.db.conn(ctx).QueryRow(ctx, `select count(*) from im_group`).Scan(&total)
	} else {
		err = g.db.conn(ctx).QueryRow(ctx, `select count(*) from im_group where create_time < $1`, *before).Scan(&total)
	}
	return total, errs.Wrap(err)
}

func (g *GroupStore) CountRangeEverydayTotal(ctx context.Context, start, end time.Time) (map[string]int64, error) {
	rs, err := g.db.conn(ctx).Query(ctx,
		`select to_char(date_trunc('day', create_time), 'YYYY-MM-DD'), count(*) from im_group
		 where create_time >= $1 and create_time < $2 group by 1`, start, end)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	res := make(map[string]int64)
	for rs.Next() {
		var (
			d string
			c int64
		)
		if err := rs.Scan(&d, &c); err != nil {
			return nil, errs.Wrap(err)
		}
		res[d] = c
	}
	return res, errs.Wrap(rs.Err())
}

func (g *GroupStore) FindJoinSortGroupID(ctx context.Context, groupIDs []string) ([]string, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	rs, err := g.db.conn(ctx).Query(ctx, `select group_id from im_group where group_id = any($1) order by create_time asc`, groupIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (g *GroupStore) SearchJoin(ctx context.Context, groupIDs []string, keyword string, p pagination.Pagination) (int64, []*model.Group, error) {
	if len(groupIDs) == 0 {
		return 0, nil, nil
	}
	var total int64
	if err := g.db.conn(ctx).QueryRow(ctx, `select count(*) from im_group where group_id = any($1) and group_id ilike $2`,
		groupIDs, "%"+keyword+"%").Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	groups, err := g.findPage(ctx, `group_id = any($1) and group_id ilike $2`, []any{groupIDs, "%" + keyword + "%"}, p)
	return total, groups, err
}
