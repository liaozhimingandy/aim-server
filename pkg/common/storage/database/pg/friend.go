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

type FriendStore struct {
	db    *DB
	owner database.VersionLog
}

func NewFriend(db *DB) database.Friend {
	return &FriendStore{db: db, owner: NewVersionLog(db, "friend")}
}

const friendSelectSQL = `select owner_user_id, friend_user_id, remark, add_source, operator_user_id, ex, is_pinned, create_time from im_friend`

func scanFriends(rs pgx.Rows) ([]*model.Friend, error) {
	var out []*model.Friend
	for rs.Next() {
		v := &model.Friend{}
		if err := rs.Scan(&v.OwnerUserID, &v.FriendUserID, &v.Remark, &v.AddSource, &v.OperatorUserID, &v.Ex, &v.IsPinned, &v.CreateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (f *FriendStore) Create(ctx context.Context, friends []*model.Friend) error {
	if len(friends) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range friends {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		batch.Queue(
			`insert into im_friend(owner_user_id, friend_user_id, remark, add_source, operator_user_id, ex, is_pinned, create_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8) on conflict (owner_user_id, friend_user_id) do nothing`,
			v.OwnerUserID, v.FriendUserID, v.Remark, v.AddSource, v.OperatorUserID, v.Ex, v.IsPinned, ct)
	}
	if err := execBatch(ctx, f.db.conn(ctx), batch); err != nil {
		return err
	}
	owners := make(map[string][]string)
	for _, v := range friends {
		owners[v.OwnerUserID] = append(owners[v.OwnerUserID], v.FriendUserID)
	}
	for owner, ids := range owners {
		if err := f.owner.IncrVersion(ctx, owner, ids, model.VersionStateInsert); err != nil {
			return err
		}
	}
	return nil
}

func (f *FriendStore) Delete(ctx context.Context, ownerUserID string, friendUserIDs []string) error {
	if len(friendUserIDs) == 0 {
		return nil
	}
	if _, err := f.db.conn(ctx).Exec(ctx, `delete from im_friend where owner_user_id=$1 and friend_user_id = any($2)`,
		ownerUserID, friendUserIDs); err != nil {
		return errs.Wrap(err)
	}
	return f.owner.IncrVersion(ctx, ownerUserID, friendUserIDs, model.VersionStateDelete)
}

var friendColumns = map[string]bool{
	"remark": true, "add_source": true, "operator_user_id": true, "ex": true, "is_pinned": true,
}

func (f *FriendStore) UpdateByMap(ctx context.Context, ownerUserID, friendUserID string, args map[string]any) error {
	if len(args) == 0 {
		return nil
	}
	sets, vals, err := buildSet(args, friendColumns)
	if err != nil {
		return err
	}
	vals = append(vals, ownerUserID, friendUserID)
	if _, err := f.db.conn(ctx).Exec(ctx, fmt.Sprintf("update im_friend set %s where owner_user_id=$%d and friend_user_id=$%d",
		joinSets(sets), len(vals)-1, len(vals)), vals...); err != nil {
		return errs.Wrap(err)
	}
	ids := []string{friendUserID}
	if _, ok := args["is_pinned"]; ok {
		ids = []string{model.VersionSortChangeID, friendUserID}
	}
	return f.owner.IncrVersion(ctx, ownerUserID, ids, model.VersionStateUpdate)
}

func (f *FriendStore) UpdateRemark(ctx context.Context, ownerUserID, friendUserID, remark string) error {
	return f.UpdateByMap(ctx, ownerUserID, friendUserID, map[string]any{"remark": remark})
}

func (f *FriendStore) Take(ctx context.Context, ownerUserID, friendUserID string) (*model.Friend, error) {
	v := &model.Friend{}
	err := f.db.conn(ctx).QueryRow(ctx, friendSelectSQL+` where owner_user_id=$1 and friend_user_id=$2`, ownerUserID, friendUserID).
		Scan(&v.OwnerUserID, &v.FriendUserID, &v.Remark, &v.AddSource, &v.OperatorUserID, &v.Ex, &v.IsPinned, &v.CreateTime)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

func (f *FriendStore) FindUserState(ctx context.Context, userID1, userID2 string) ([]*model.Friend, error) {
	rs, err := f.db.conn(ctx).Query(ctx, friendSelectSQL+` where (owner_user_id=$1 and friend_user_id=$2) or (owner_user_id=$2 and friend_user_id=$1)`,
		userID1, userID2)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanFriends(rs)
}

func (f *FriendStore) FindFriends(ctx context.Context, ownerUserID string, friendUserIDs []string) ([]*model.Friend, error) {
	if len(friendUserIDs) == 0 {
		return nil, nil
	}
	rs, err := f.db.conn(ctx).Query(ctx, friendSelectSQL+` where owner_user_id=$1 and friend_user_id = any($2)`, ownerUserID, friendUserIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanFriends(rs)
}

func (f *FriendStore) FindReversalFriends(ctx context.Context, friendUserID string, ownerUserIDs []string) ([]*model.Friend, error) {
	if len(ownerUserIDs) == 0 {
		return nil, nil
	}
	rs, err := f.db.conn(ctx).Query(ctx, friendSelectSQL+` where owner_user_id = any($1) and friend_user_id=$2`, ownerUserIDs, friendUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanFriends(rs)
}

const friendOrderBy = ` order by is_pinned desc, create_time asc`

func (f *FriendStore) FindOwnerFriends(ctx context.Context, ownerUserID string, p pagination.Pagination) (int64, []*model.Friend, error) {
	var total int64
	if err := f.db.conn(ctx).QueryRow(ctx, `select count(*) from im_friend where owner_user_id=$1`, ownerUserID).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := f.db.conn(ctx).Query(ctx, friendSelectSQL+` where owner_user_id=$1`+friendOrderBy+` limit $2 offset $3`,
		ownerUserID, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanFriends(rs)
	return total, list, err
}

func (f *FriendStore) FindInWhoseFriends(ctx context.Context, friendUserID string, p pagination.Pagination) (int64, []*model.Friend, error) {
	var total int64
	if err := f.db.conn(ctx).QueryRow(ctx, `select count(*) from im_friend where friend_user_id=$1`, friendUserID).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := f.db.conn(ctx).Query(ctx, friendSelectSQL+` where friend_user_id=$1`+friendOrderBy+` limit $2 offset $3`,
		friendUserID, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanFriends(rs)
	return total, list, err
}

func (f *FriendStore) FindFriendUserIDs(ctx context.Context, ownerUserID string) ([]string, error) {
	rs, err := f.db.conn(ctx).Query(ctx, `select friend_user_id from im_friend where owner_user_id=$1`+friendOrderBy, ownerUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func scanStrings(rs pgx.Rows) ([]string, error) {
	var out []string
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, s)
	}
	return out, errs.Wrap(rs.Err())
}

func (f *FriendStore) UpdateFriends(ctx context.Context, ownerUserID string, friendUserIDs []string, val map[string]any) error {
	if len(friendUserIDs) == 0 || len(val) == 0 {
		return nil
	}
	sets, vals, err := buildSet(val, friendColumns)
	if err != nil {
		return err
	}
	vals = append(vals, ownerUserID, friendUserIDs)
	if _, err := f.db.conn(ctx).Exec(ctx, fmt.Sprintf("update im_friend set %s where owner_user_id=$%d and friend_user_id = any($%d)",
		joinSets(sets), len(vals)-1, len(vals)), vals...); err != nil {
		return errs.Wrap(err)
	}
	ids := friendUserIDs
	if _, ok := val["is_pinned"]; ok {
		ids = append([]string{model.VersionSortChangeID}, friendUserIDs...)
	}
	return f.owner.IncrVersion(ctx, ownerUserID, ids, model.VersionStateUpdate)
}

func (f *FriendStore) FindIncrVersion(ctx context.Context, ownerUserID string, version uint, limit int) (*model.VersionLog, error) {
	return f.owner.FindChangeLog(ctx, ownerUserID, version, limit)
}

func (f *FriendStore) FindFriendUserID(ctx context.Context, friendUserID string) ([]string, error) {
	rs, err := f.db.conn(ctx).Query(ctx, `select owner_user_id from im_friend where friend_user_id=$1`+friendOrderBy, friendUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (f *FriendStore) FindOwnerFriendUserIds(ctx context.Context, ownerUserID string, limit int) ([]string, error) {
	rs, err := f.db.conn(ctx).Query(ctx, `select friend_user_id from im_friend where owner_user_id=$1`+friendOrderBy+` limit $2`, ownerUserID, limit)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (f *FriendStore) IncrVersion(ctx context.Context, ownerUserID string, friendUserIDs []string, state int32) error {
	return f.owner.IncrVersion(ctx, ownerUserID, friendUserIDs, state)
}

func (f *FriendStore) IsUpdateIsPinned(data map[string]any) bool {
	if data == nil {
		return false
	}
	_, ok := data["is_pinned"]
	return ok
}
