package pg

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type ObjectStore struct {
	db *DB
}

func NewObject(db *DB) database.ObjectInfo {
	return &ObjectStore{db: db}
}

func (o *ObjectStore) SetObject(ctx context.Context, obj *model.Object) error {
	ct := obj.CreateTime
	if ct.IsZero() {
		ct = time.Now()
	}
	_, err := o.db.conn(ctx).Exec(ctx,
		`insert into im_object(name, user_id, hash, engine, key, size, content_type, group_name, create_time)
		 values($1,$2,$3,$4,$5,$6,$7,$8,$9)
		 on conflict (name, user_id) do update set hash=excluded.hash, engine=excluded.engine, key=excluded.key,
		 size=excluded.size, content_type=excluded.content_type, group_name=excluded.group_name, create_time=excluded.create_time`,
		obj.Name, obj.UserID, obj.Hash, obj.Engine, obj.Key, obj.Size, obj.ContentType, obj.Group, ct)
	return errs.Wrap(err)
}

const objectSelectSQL = `select name, user_id, hash, engine, key, size, content_type, group_name, create_time from im_object`

func scanObjects(rs pgx.Rows) ([]*model.Object, error) {
	var out []*model.Object
	for rs.Next() {
		v := &model.Object{}
		if err := rs.Scan(&v.Name, &v.UserID, &v.Hash, &v.Engine, &v.Key, &v.Size, &v.ContentType, &v.Group, &v.CreateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (o *ObjectStore) Take(ctx context.Context, engine, name string) (*model.Object, error) {
	var rs pgx.Rows
	var err error
	if engine == "" {
		rs, err = o.db.conn(ctx).Query(ctx, objectSelectSQL+` where name=$1 limit 1`, name)
	} else {
		rs, err = o.db.conn(ctx).Query(ctx, objectSelectSQL+` where name=$1 and engine=$2 limit 1`, name, engine)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanObjects(rs)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	return list[0], nil
}

func (o *ObjectStore) Delete(ctx context.Context, engine string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	_, err := o.db.conn(ctx).Exec(ctx, `delete from im_object where engine=$1 and name = any($2)`, engine, names)
	return errs.Wrap(err)
}

// expiredAvatarGuard 把「正被用户/群头像引用」的对象排除在过期清理之外。
// 头像走的是通用上传接口（group_name 为空），如果直接按天清理会把还在用的头像删掉，
// 因此这里按 face_url 匹配：既支持存完整地址（.../object/<name>），也支持只存 name。
const expiredAvatarGuard = ` and not exists (
			select 1 from im_user u
			where u.face_url <> '' and (u.face_url = im_object.name or u.face_url like '%/' || im_object.name))
		and not exists (
			select 1 from im_group g
			where g.face_url <> '' and (g.face_url = im_object.name or g.face_url like '%/' || im_object.name))`

// avatarObjectGroup 是头像对象的 group_name（服务端代理上传写入，见 internal/api/avatar.go）。
//
// 头像按分组永久保留：清理任务只按 deleteObjectType 选分组，avatar 本不在其中；
// 这里再在 SQL 上硬排除一次，避免以后有人把 avatar 误配进清理列表、把线上头像批量删掉。
const avatarObjectGroup = "avatar"

func (o *ObjectStore) FindExpirationObject(ctx context.Context, engine string, expiration time.Time, needDelType []string, count int64) ([]*model.Object, error) {
	sql := objectSelectSQL + ` where engine=$1 and create_time < $2 and group_name = any($3)` + expiredAvatarGuard +
		` and group_name <> $4`
	args := []any{engine, expiration, needDelType, avatarObjectGroup}
	if count > 0 {
		sql += ` limit $5`
		args = append(args, count)
	}
	rs, err := o.db.conn(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanObjects(rs)
}

func (o *ObjectStore) GetKeyCount(ctx context.Context, engine, key string) (int64, error) {
	var total int64
	err := o.db.conn(ctx).QueryRow(ctx, `select count(*) from im_object where engine=$1 and key=$2`, engine, key).Scan(&total)
	return total, errs.Wrap(err)
}

func (o *ObjectStore) GetEngineCount(ctx context.Context, engine string) (int64, error) {
	var total int64
	err := o.db.conn(ctx).QueryRow(ctx, `select count(*) from im_object where engine=$1`, engine).Scan(&total)
	return total, errs.Wrap(err)
}

func (o *ObjectStore) GetEngineInfo(ctx context.Context, engine string, limit, skip int) ([]*model.Object, error) {
	rs, err := o.db.conn(ctx).Query(ctx, objectSelectSQL+` where engine=$1 order by create_time limit $2 offset $3`, engine, limit, skip)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanObjects(rs)
}

func (o *ObjectStore) UpdateEngine(ctx context.Context, oldEngine, oldName, newEngine string) error {
	_, err := o.db.conn(ctx).Exec(ctx, `update im_object set engine=$3 where engine=$1 and name=$2`, oldEngine, oldName, newEngine)
	return errs.Wrap(err)
}
