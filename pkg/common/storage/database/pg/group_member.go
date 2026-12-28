package pg

import (
	"context"
	"fmt"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type GroupMemberStore struct {
	db     *DB
	member database.VersionLog
	join   database.VersionLog
}

func NewGroupMember(db *DB) database.GroupMember {
	return &GroupMemberStore{db: db, member: NewVersionLog(db, "group_member"), join: NewVersionLog(db, "group_join")}
}

const groupMemberSelectSQL = `select group_id, user_id, nickname, face_url, role_level, join_source, inviter_user_id,
 operator_user_id, ex, join_time, mute_end_time from group_member`

func scanGroupMembers(rs pgx.Rows) ([]*model.GroupMember, error) {
	var out []*model.GroupMember
	for rs.Next() {
		v := &model.GroupMember{}
		var muteEnd *time.Time
		if err := rs.Scan(&v.GroupID, &v.UserID, &v.Nickname, &v.FaceURL, &v.RoleLevel, &v.JoinSource,
			&v.InviterUserID, &v.OperatorUserID, &v.Ex, &v.JoinTime, &muteEnd); err != nil {
			return nil, errs.Wrap(err)
		}
		if muteEnd != nil {
			v.MuteEndTime = *muteEnd
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (g *GroupMemberStore) Create(ctx context.Context, members []*model.GroupMember) error {
	if len(members) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range members {
		jt := v.JoinTime
		if jt.IsZero() {
			jt = time.Now()
		}
		var muteEnd any
		if !v.MuteEndTime.IsZero() {
			muteEnd = v.MuteEndTime
		}
		batch.Queue(
			`insert into group_member(group_id, user_id, nickname, face_url, role_level, join_source, inviter_user_id,
			 operator_user_id, ex, join_time, mute_end_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) on conflict (group_id, user_id) do nothing`,
			v.GroupID, v.UserID, v.Nickname, v.FaceURL, v.RoleLevel, v.JoinSource, v.InviterUserID,
			v.OperatorUserID, v.Ex, jt, muteEnd)
	}
	if err := execBatch(ctx, g.db.conn(ctx), batch); err != nil {
		return err
	}
	byGroup := make(map[string][]string)
	byUser := make(map[string][]string)
	for _, v := range members {
		byGroup[v.GroupID] = append(byGroup[v.GroupID], v.UserID)
		byUser[v.UserID] = append(byUser[v.UserID], v.GroupID)
	}
	for groupID, userIDs := range byGroup {
		if err := g.member.IncrVersion(ctx, groupID, userIDs, model.VersionStateInsert); err != nil {
			return err
		}
	}
	for userID, groupIDs := range byUser {
		if err := g.join.IncrVersion(ctx, userID, groupIDs, model.VersionStateInsert); err != nil {
			return err
		}
	}
	return nil
}

func (g *GroupMemberStore) Delete(ctx context.Context, groupID string, userIDs []string) error {
	if len(userIDs) == 0 {
		if _, err := g.db.conn(ctx).Exec(ctx, `delete from group_member where group_id=$1`, groupID); err != nil {
			return errs.Wrap(err)
		}
		return g.member.Delete(ctx, groupID)
	}
	if _, err := g.db.conn(ctx).Exec(ctx, `delete from group_member where group_id=$1 and user_id = any($2)`, groupID, userIDs); err != nil {
		return errs.Wrap(err)
	}
	if err := g.member.IncrVersion(ctx, groupID, userIDs, model.VersionStateDelete); err != nil {
		return err
	}
	for _, userID := range userIDs {
		if err := g.join.IncrVersion(ctx, userID, []string{groupID}, model.VersionStateDelete); err != nil {
			return err
		}
	}
	return nil
}

func (g *GroupMemberStore) Update(ctx context.Context, groupID, userID string, data map[string]any) error {
	if len(data) == 0 {
		return nil
	}
	sets, vals, err := buildSet(data, groupMemberColumns)
	if err != nil {
		return err
	}
	vals = append(vals, groupID, userID)
	if _, err := g.db.conn(ctx).Exec(ctx, fmt.Sprintf("update group_member set %s where group_id=$%d and user_id=$%d",
		joinSets(sets), len(vals)-1, len(vals)), vals...); err != nil {
		return errs.Wrap(err)
	}
	ids := []string{userID}
	if g.IsUpdateRoleLevel(data) {
		ids = []string{model.VersionSortChangeID, userID}
	}
	return g.member.IncrVersion(ctx, groupID, ids, model.VersionStateUpdate)
}

var groupMemberColumns = map[string]bool{
	"nickname": true, "face_url": true, "role_level": true, "join_source": true, "inviter_user_id": true,
	"operator_user_id": true, "ex": true, "mute_end_time": true,
}

func (g *GroupMemberStore) UpdateRoleLevel(ctx context.Context, groupID, userID string, roleLevel int32) error {
	return g.Update(ctx, groupID, userID, map[string]any{"role_level": roleLevel})
}

func (g *GroupMemberStore) UpdateUserRoleLevels(ctx context.Context, groupID, firstUserID string, firstUserRoleLevel int32, secondUserID string, secondUserRoleLevel int32) error {
	if err := g.UpdateRoleLevel(ctx, groupID, firstUserID, firstUserRoleLevel); err != nil {
		return err
	}
	if secondUserID == "" {
		return nil
	}
	return g.UpdateRoleLevel(ctx, groupID, secondUserID, secondUserRoleLevel)
}

func (g *GroupMemberStore) FindMemberUserID(ctx context.Context, groupID string) ([]string, error) {
	rs, err := g.db.conn(ctx).Query(ctx, `select user_id from group_member where group_id=$1 order by join_time asc`, groupID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (g *GroupMemberStore) Take(ctx context.Context, groupID, userID string) (*model.GroupMember, error) {
	var (
		v       model.GroupMember
		muteEnd *time.Time
	)
	err := g.db.conn(ctx).QueryRow(ctx, groupMemberSelectSQL+` where group_id=$1 and user_id=$2`, groupID, userID).
		Scan(&v.GroupID, &v.UserID, &v.Nickname, &v.FaceURL, &v.RoleLevel, &v.JoinSource, &v.InviterUserID,
			&v.OperatorUserID, &v.Ex, &v.JoinTime, &muteEnd)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if muteEnd != nil {
		v.MuteEndTime = *muteEnd
	}
	return &v, nil
}

func (g *GroupMemberStore) Find(ctx context.Context, groupID string, userIDs []string) ([]*model.GroupMember, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rs, err := g.db.conn(ctx).Query(ctx, groupMemberSelectSQL+` where group_id=$1 and user_id = any($2)`, groupID, userIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanGroupMembers(rs)
}

func (g *GroupMemberStore) FindInGroup(ctx context.Context, userID string, groupIDs []string) ([]*model.GroupMember, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	rs, err := g.db.conn(ctx).Query(ctx, groupMemberSelectSQL+` where user_id=$1 and group_id = any($2)`, userID, groupIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanGroupMembers(rs)
}

func (g *GroupMemberStore) TakeOwner(ctx context.Context, groupID string) (*model.GroupMember, error) {
	rs, err := g.db.conn(ctx).Query(ctx, groupMemberSelectSQL+` where group_id=$1 and role_level=$2 limit 1`, groupID, constant.GroupOwner)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanGroupMembers(rs)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	return list[0], nil
}

func (g *GroupMemberStore) SearchMember(ctx context.Context, keyword, groupID string, p pagination.Pagination) (int64, []*model.GroupMember, error) {
	where := `group_id=$1`
	args := []any{groupID}
	if keyword != "" {
		args = append(args, "%"+keyword+"%")
		where += fmt.Sprintf(" and (user_id ilike $%d or nickname ilike $%d)", len(args), len(args))
	}
	var total int64
	if err := g.db.conn(ctx).QueryRow(ctx, `select count(*) from group_member where `+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := g.db.conn(ctx).Query(ctx, groupMemberSelectSQL+` where `+where+
		fmt.Sprintf(" order by join_time asc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanGroupMembers(rs)
	return total, list, err
}

func (g *GroupMemberStore) FindRoleLevelUserIDs(ctx context.Context, groupID string, roleLevel int32) ([]string, error) {
	rs, err := g.db.conn(ctx).Query(ctx, `select user_id from group_member where group_id=$1 and role_level=$2`, groupID, roleLevel)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (g *GroupMemberStore) FindUserJoinedGroupID(ctx context.Context, userID string) ([]string, error) {
	rs, err := g.db.conn(ctx).Query(ctx, `select group_id from group_member where user_id=$1`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (g *GroupMemberStore) TakeGroupMemberNum(ctx context.Context, groupID string) (int64, error) {
	var total int64
	err := g.db.conn(ctx).QueryRow(ctx, `select count(*) from group_member where group_id=$1`, groupID).Scan(&total)
	return total, errs.Wrap(err)
}

func (g *GroupMemberStore) FindUserManagedGroupID(ctx context.Context, userID string) ([]string, error) {
	rs, err := g.db.conn(ctx).Query(ctx, `select group_id from group_member where user_id=$1 and role_level = any($2)`, userID,
		[]int32{constant.GroupOwner, constant.GroupAdmin})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (g *GroupMemberStore) IsUpdateRoleLevel(data map[string]any) bool {
	_, ok := data["role_level"]
	return ok
}

func (g *GroupMemberStore) JoinGroupIncrVersion(ctx context.Context, userID string, groupIDs []string, state int32) error {
	return g.join.IncrVersion(ctx, userID, groupIDs, state)
}

func (g *GroupMemberStore) MemberGroupIncrVersion(ctx context.Context, groupID string, userIDs []string, state int32) error {
	if len(userIDs) == 0 {
		return g.member.Delete(ctx, groupID)
	}
	return g.member.IncrVersion(ctx, groupID, userIDs, state)
}

func (g *GroupMemberStore) FindMemberIncrVersion(ctx context.Context, groupID string, version uint, limit int) (*model.VersionLog, error) {
	return g.member.FindChangeLog(ctx, groupID, version, limit)
}

func (g *GroupMemberStore) BatchFindMemberIncrVersion(ctx context.Context, groupIDs []string, versions []uint, limits []int) ([]*model.VersionLog, error) {
	return g.member.BatchFindChangeLog(ctx, groupIDs, versions, limits)
}

func (g *GroupMemberStore) FindJoinIncrVersion(ctx context.Context, userID string, version uint, limit int) (*model.VersionLog, error) {
	return g.join.FindChangeLog(ctx, userID, version, limit)
}
