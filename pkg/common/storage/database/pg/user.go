package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aim-im/aim-protocol/user"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// UserStore 是 database.User 的 PostgreSQL 实现。
type UserStore struct {
	db *DB
}

func NewUser(db *DB) database.User {
	return &UserStore{db: db}
}

func (u *UserStore) Create(ctx context.Context, users []*model.User) error {
	if len(users) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range users {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		batch.Queue(
			`insert into im_user(user_id, nickname, face_url, ex, app_manager_level, global_recv_msg_opt, create_time, update_time)
			 values($1,$2,$3,$4,$5,$6,$7,now())
			 on conflict (user_id) do nothing`,
			v.UserID, v.Nickname, v.FaceURL, v.Ex, v.AppMangerLevel, v.GlobalRecvMsgOpt, ct)
	}
	return execBatch(ctx, u.db.conn(ctx), batch)
}

var userColumns = map[string]bool{
	"nickname": true, "face_url": true, "ex": true, "app_manager_level": true, "global_recv_msg_opt": true,
}

func (u *UserStore) UpdateByMap(ctx context.Context, userID string, args map[string]any) error {
	if len(args) == 0 {
		return nil
	}
	sets, vals, err := buildSet(args, userColumns)
	if err != nil {
		return err
	}
	vals = append(vals, userID)
	_, err = u.db.conn(ctx).Exec(ctx, fmt.Sprintf("update im_user set %s, update_time=now() where user_id=$%d", strings.Join(sets, ", "), len(vals)), vals...)
	return errs.Wrap(err)
}

const userSelectSQL = `select user_id, nickname, face_url, ex, app_manager_level, global_recv_msg_opt, create_time, coalesce(user_name,'') from im_user`

func scanUsers(rs pgx.Rows) ([]*model.User, error) {
	var out []*model.User
	for rs.Next() {
		v := &model.User{}
		if err := rs.Scan(&v.UserID, &v.Nickname, &v.FaceURL, &v.Ex, &v.AppMangerLevel, &v.GlobalRecvMsgOpt, &v.CreateTime, &v.UserName); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, rs.Err()
}

func (u *UserStore) Find(ctx context.Context, userIDs []string) ([]*model.User, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` where user_id = any($1)`, userIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanUsers(rs)
}

func (u *UserStore) Take(ctx context.Context, userID string) (*model.User, error) {
	v := &model.User{}
	err := u.db.conn(ctx).QueryRow(ctx, userSelectSQL+` where user_id=$1`, userID).
		Scan(&v.UserID, &v.Nickname, &v.FaceURL, &v.Ex, &v.AppMangerLevel, &v.GlobalRecvMsgOpt, &v.CreateTime, &v.UserName)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

func (u *UserStore) TakeNotification(ctx context.Context, level int64) ([]*model.User, error) {
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` where app_manager_level=$1`, level)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanUsers(rs)
}

func (u *UserStore) TakeByNickname(ctx context.Context, nickname string) ([]*model.User, error) {
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` where nickname=$1`, nickname)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanUsers(rs)
}

func (u *UserStore) Page(ctx context.Context, p pagination.Pagination) (int64, []*model.User, error) {
	var total int64
	if err := u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user`).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` order by user_id limit $1 offset $2`,
		p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	users, err := scanUsers(rs)
	return total, users, err
}

func (u *UserStore) PageFindUser(ctx context.Context, level1, level2 int64, p pagination.Pagination) (int64, []*model.User, error) {
	var total int64
	if err := u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user where app_manager_level = any($1)`, []int64{level1, level2}).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` where app_manager_level = any($1) order by user_id limit $2 offset $3`,
		[]int64{level1, level2}, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	users, err := scanUsers(rs)
	return total, users, err
}

func (u *UserStore) PageFindUserWithKeyword(ctx context.Context, level1, level2 int64, userID, nickName string, p pagination.Pagination) (int64, []*model.User, error) {
	where := `app_manager_level = any($1)`
	args := []any{[]int64{level1, level2}}
	if userID != "" || nickName != "" {
		conds := make([]string, 0, 2)
		if userID != "" {
			args = append(args, "%"+userID+"%")
			conds = append(conds, fmt.Sprintf("user_id ilike $%d", len(args)))
		}
		if nickName != "" {
			args = append(args, "%"+nickName+"%")
			conds = append(conds, fmt.Sprintf("nickname ilike $%d", len(args)))
		}
		where += " and (" + strings.Join(conds, " or ") + ")"
	}
	var total int64
	if err := u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user where `+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+` where `+where+fmt.Sprintf(" order by user_id limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	users, err := scanUsers(rs)
	return total, users, err
}

func (u *UserStore) Exist(ctx context.Context, userID string) (bool, error) {
	var exist bool
	if err := u.db.conn(ctx).QueryRow(ctx, `select exists(select 1 from im_user where user_id=$1)`, userID).Scan(&exist); err != nil {
		return false, errs.Wrap(err)
	}
	return exist, nil
}

func (u *UserStore) GetAllUserID(ctx context.Context, p pagination.Pagination) (int64, []string, error) {
	var total int64
	if err := u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user`).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := u.db.conn(ctx).Query(ctx, `select user_id from im_user order by user_id limit $1 offset $2`,
		p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	var ids []string
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return 0, nil, errs.Wrap(err)
		}
		ids = append(ids, id)
	}
	return total, ids, errs.Wrap(rs.Err())
}

func (u *UserStore) GetUserGlobalRecvMsgOpt(ctx context.Context, userID string) (int, error) {
	var opt int
	err := u.db.conn(ctx).QueryRow(ctx, `select global_recv_msg_opt from im_user where user_id=$1`, userID).Scan(&opt)
	if err == pgx.ErrNoRows {
		return 0, errs.Wrap(database.ErrRecordNotFound)
	}
	return opt, errs.Wrap(err)
}

func (u *UserStore) CountTotal(ctx context.Context, before *time.Time) (int64, error) {
	var total int64
	var err error
	if before == nil {
		err = u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user`).Scan(&total)
	} else {
		err = u.db.conn(ctx).QueryRow(ctx, `select count(*) from im_user where create_time < $1`, *before).Scan(&total)
	}
	return total, errs.Wrap(err)
}

func (u *UserStore) CountRangeEverydayTotal(ctx context.Context, start, end time.Time) (map[string]int64, error) {
	rs, err := u.db.conn(ctx).Query(ctx,
		`select to_char(date_trunc('day', create_time), 'YYYY-MM-DD') as d, count(*) from im_user
		 where create_time >= $1 and create_time < $2 group by d`, start, end)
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

func (u *UserStore) SortQuery(ctx context.Context, userIDName map[string]string, asc bool) ([]*model.User, error) {
	if len(userIDName) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(userIDName))
	for id := range userIDName {
		ids = append(ids, id)
	}
	dir := "desc"
	if asc {
		dir = "asc"
	}
	orderExpr := "nickname"
	var caseSQL strings.Builder
	args := []any{ids}
	if len(userIDName) > 0 {
		caseSQL.WriteString("case user_id")
		for id, name := range userIDName {
			if name == "" {
				continue
			}
			args = append(args, id, name)
			caseSQL.WriteString(fmt.Sprintf(" when $%d then $%d", len(args)-1, len(args)))
		}
		caseSQL.WriteString(" end")
		orderExpr = "coalesce(" + caseSQL.String() + ", nickname)"
	}
	rs, err := u.db.conn(ctx).Query(ctx, userSelectSQL+fmt.Sprintf(" where user_id = any($1) order by %s %s", orderExpr, dir), args...)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanUsers(rs)
}

// ---------- 用户命令（原 userCommands 集合） ----------

func (u *UserStore) AddUserCommand(ctx context.Context, userID string, Type int32, UUID, value, ex string) error {
	_, err := u.db.conn(ctx).Exec(ctx,
		`insert into user_command(user_id, type, uuid, value, ex, create_time) values($1,$2,$3,$4,$5,$6)
		 on conflict (user_id, type, uuid) do update set value=excluded.value, ex=excluded.ex`,
		userID, Type, UUID, value, ex, time.Now().Unix())
	return errs.Wrap(err)
}

func (u *UserStore) DeleteUserCommand(ctx context.Context, userID string, Type int32, UUID string) error {
	tag, err := u.db.conn(ctx).Exec(ctx, `delete from user_command where user_id=$1 and type=$2 and uuid=$3`, userID, Type, UUID)
	if err != nil {
		return errs.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return errs.Wrap(errs.ErrRecordNotFound)
	}
	return nil
}

func (u *UserStore) UpdateUserCommand(ctx context.Context, userID string, Type int32, UUID string, val map[string]any) error {
	if len(val) == 0 {
		return nil
	}
	sets, vals, err := buildSet(val, map[string]bool{"value": true, "ex": true})
	if err != nil {
		return err
	}
	vals = append(vals, userID, Type, UUID)
	tag, err := u.db.conn(ctx).Exec(ctx, fmt.Sprintf(
		"update user_command set %s where user_id=$%d and type=$%d and uuid=$%d",
		strings.Join(sets, ", "), len(vals)-2, len(vals)-1, len(vals)), vals...)
	if err != nil {
		return errs.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return errs.Wrap(errs.ErrRecordNotFound)
	}
	return nil
}

func (u *UserStore) GetUserCommand(ctx context.Context, userID string, Type int32) ([]*user.CommandInfoResp, error) {
	rs, err := u.db.conn(ctx).Query(ctx,
		`select type, uuid, value, create_time, ex from user_command where user_id=$1 and type=$2 order by create_time`, userID, Type)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	cmds := make([]*user.CommandInfoResp, 0)
	for rs.Next() {
		c := &user.CommandInfoResp{}
		if err := rs.Scan(&c.Type, &c.Uuid, &c.Value, &c.CreateTime, &c.Ex); err != nil {
			return nil, errs.Wrap(err)
		}
		cmds = append(cmds, c)
	}
	return cmds, errs.Wrap(rs.Err())
}

func (u *UserStore) GetAllUserCommand(ctx context.Context, userID string) ([]*user.AllCommandInfoResp, error) {
	rs, err := u.db.conn(ctx).Query(ctx,
		`select type, uuid, value, create_time, ex from user_command where user_id=$1 order by create_time`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	cmds := make([]*user.AllCommandInfoResp, 0)
	for rs.Next() {
		c := &user.AllCommandInfoResp{}
		if err := rs.Scan(&c.Type, &c.Uuid, &c.Value, &c.CreateTime, &c.Ex); err != nil {
			return nil, errs.Wrap(err)
		}
		cmds = append(cmds, c)
	}
	return cmds, errs.Wrap(rs.Err())
}

// ---------- 公开用户名（user_name）----------
//
// 唯一性由数据库表达式唯一索引 uk_im_user_user_name(lower(user_name)) 保证：
// 并发设置同名时，只有一个 UPDATE 能成功，另一个拿到 SQLSTATE 23505，
// 这里统一转换成 database.ErrDuplicateKey，由上层翻译成"用户名已被占用"。
// 绝不采用"先 SELECT 判断再写入"的方式——那是有竞态的错误做法。

// GetUserName 返回用户的公开用户名（未设置时返回空串）。
func (u *UserStore) GetUserName(ctx context.Context, userID string) (string, error) {
	var name string
	err := u.db.conn(ctx).QueryRow(ctx,
		`select coalesce(user_name,'') from im_user where user_id=$1`, userID).Scan(&name)
	if err == pgx.ErrNoRows {
		return "", errs.Wrap(database.ErrRecordNotFound)
	}
	return name, errs.Wrap(err)
}

// SetUserName 设置或修改用户名。name 为空字符串表示清除（置 NULL，释放该用户名）。
func (u *UserStore) SetUserName(ctx context.Context, userID string, name string) error {
	tag, err := u.db.conn(ctx).Exec(ctx,
		`update im_user set user_name = nullif($2,''), update_time = now() where user_id=$1`, userID, name)
	if err != nil {
		if isUniqueViolation(err) {
			return errs.Wrap(database.ErrDuplicateKey)
		}
		return errs.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return errs.Wrap(database.ErrRecordNotFound)
	}
	return nil
}

// FindByUserName 按用户名精确查找（大小写不敏感）。未设置用户名时返回 ErrRecordNotFound。
func (u *UserStore) FindByUserName(ctx context.Context, name string) (*model.User, error) {
	if name == "" {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	v := &model.User{}
	err := u.db.conn(ctx).QueryRow(ctx, userSelectSQL+` where lower(user_name) = lower($1)`, name).
		Scan(&v.UserID, &v.Nickname, &v.FaceURL, &v.Ex, &v.AppMangerLevel, &v.GlobalRecvMsgOpt, &v.CreateTime, &v.UserName)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

// isUniqueViolation 判断是否为唯一约束冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}
