package pg

import (
	"context"
	"time"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type BlackStore struct {
	db *DB
}

func NewBlack(db *DB) database.Black {
	return &BlackStore{db: db}
}

func (b *BlackStore) Create(ctx context.Context, blacks []*model.Black) error {
	if len(blacks) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range blacks {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		batch.Queue(
			`insert into blacklist(owner_user_id, block_user_id, add_source, operator_user_id, ex, create_time)
			 values($1,$2,$3,$4,$5,$6) on conflict (owner_user_id, block_user_id) do nothing`,
			v.OwnerUserID, v.BlockUserID, v.AddSource, v.OperatorUserID, v.Ex, ct)
	}
	return execBatch(ctx, b.db.conn(ctx), batch)
}

func (b *BlackStore) Delete(ctx context.Context, blacks []*model.Black) error {
	if len(blacks) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range blacks {
		batch.Queue(`delete from blacklist where owner_user_id=$1 and block_user_id=$2`,
			v.OwnerUserID, v.BlockUserID)
	}
	return execBatch(ctx, b.db.conn(ctx), batch)
}

const blackSelectSQL = `select owner_user_id, block_user_id, add_source, operator_user_id, ex, create_time from blacklist`

func scanBlacks(rs pgx.Rows) ([]*model.Black, error) {
	var out []*model.Black
	for rs.Next() {
		v := &model.Black{}
		if err := rs.Scan(&v.OwnerUserID, &v.BlockUserID, &v.AddSource, &v.OperatorUserID, &v.Ex, &v.CreateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (b *BlackStore) Find(ctx context.Context, blacks []*model.Black) ([]*model.Black, error) {
	if len(blacks) == 0 {
		return nil, nil
	}
	owners := make([]string, 0, len(blacks))
	blocks := make([]string, 0, len(blacks))
	for _, v := range blacks {
		owners = append(owners, v.OwnerUserID)
		blocks = append(blocks, v.BlockUserID)
	}
	rs, err := b.db.conn(ctx).Query(ctx,
		blackSelectSQL+` where (owner_user_id, block_user_id) in (select * from unnest($1::text[], $2::text[]))`,
		owners, blocks)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	rows, err := scanBlacks(rs)
	if err != nil {
		return nil, err
	}
	// 保持入参顺序，行为与逐条查询一致。
	index := make(map[string]*model.Black, len(rows))
	for _, v := range rows {
		index[v.OwnerUserID+"\x00"+v.BlockUserID] = v
	}
	result := make([]*model.Black, 0, len(rows))
	for _, v := range blacks {
		if one, ok := index[v.OwnerUserID+"\x00"+v.BlockUserID]; ok {
			result = append(result, one)
		}
	}
	return result, nil
}

func (b *BlackStore) Take(ctx context.Context, ownerUserID, blockUserID string) (*model.Black, error) {
	v := &model.Black{}
	err := b.db.conn(ctx).QueryRow(ctx, blackSelectSQL+` where owner_user_id=$1 and block_user_id=$2`, ownerUserID, blockUserID).
		Scan(&v.OwnerUserID, &v.BlockUserID, &v.AddSource, &v.OperatorUserID, &v.Ex, &v.CreateTime)
	if err == pgx.ErrNoRows {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

func (b *BlackStore) FindOwnerBlacks(ctx context.Context, ownerUserID string, p pagination.Pagination) (int64, []*model.Black, error) {
	var total int64
	if err := b.db.conn(ctx).QueryRow(ctx, `select count(*) from blacklist where owner_user_id=$1`, ownerUserID).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	rs, err := b.db.conn(ctx).Query(ctx, blackSelectSQL+` where owner_user_id=$1 order by create_time desc limit $2 offset $3`,
		ownerUserID, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanBlacks(rs)
	return total, list, err
}

func (b *BlackStore) FindOwnerBlackInfos(ctx context.Context, ownerUserID string, userIDs []string) ([]*model.Black, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rs, err := b.db.conn(ctx).Query(ctx, blackSelectSQL+` where owner_user_id=$1 and block_user_id = any($2)`,
		ownerUserID, userIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanBlacks(rs)
}

func (b *BlackStore) FindBlackUserIDs(ctx context.Context, ownerUserID string) ([]string, error) {
	rs, err := b.db.conn(ctx).Query(ctx, `select block_user_id from blacklist where owner_user_id=$1`, ownerUserID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	var ids []string
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return nil, errs.Wrap(err)
		}
		ids = append(ids, id)
	}
	return ids, errs.Wrap(rs.Err())
}
