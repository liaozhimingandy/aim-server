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

type LogStore struct {
	db *DB
}

func NewLog(db *DB) database.Log {
	return &LogStore{db: db}
}

func (l *LogStore) Create(ctx context.Context, logs []*model.Log) error {
	if len(logs) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range logs {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		batch.Queue(
			`insert into logs(log_id, platform, user_id, url, file_name, system_type, app_framework, version, ex, create_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) on conflict (log_id) do nothing`,
			v.LogID, v.Platform, v.UserID, v.Url, v.FileName, v.SystemType, v.AppFramework, v.Version, v.Ex, ct)
	}
	return execBatch(ctx, l.db.conn(ctx), batch)
}

const logSelectSQL = `select log_id, platform, user_id, url, file_name, system_type, app_framework, version, ex, create_time from logs`

func scanLogs(rs pgx.Rows) ([]*model.Log, error) {
	var out []*model.Log
	for rs.Next() {
		v := &model.Log{}
		if err := rs.Scan(&v.LogID, &v.Platform, &v.UserID, &v.Url, &v.FileName, &v.SystemType, &v.AppFramework, &v.Version, &v.Ex, &v.CreateTime); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (l *LogStore) Search(ctx context.Context, keyword string, start, end time.Time, p pagination.Pagination) (int64, []*model.Log, error) {
	where := `create_time >= $1 and create_time < $2`
	args := []any{start, end}
	if keyword != "" {
		args = append(args, "%"+keyword+"%")
		where += fmt.Sprintf(" and (log_id ilike $%d or user_id ilike $%d or file_name ilike $%d)", len(args), len(args), len(args))
	}
	var total int64
	if err := l.db.conn(ctx).QueryRow(ctx, `select count(*) from logs where `+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	args = append(args, p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	rs, err := l.db.conn(ctx).Query(ctx, logSelectSQL+` where `+where+
		fmt.Sprintf(" order by create_time desc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanLogs(rs)
	return total, list, err
}

func (l *LogStore) Delete(ctx context.Context, logIDs []string, userID string) error {
	if len(logIDs) == 0 {
		return nil
	}
	if userID != "" {
		_, err := l.db.conn(ctx).Exec(ctx, `delete from logs where log_id = any($1) and user_id=$2`, logIDs, userID)
		return errs.Wrap(err)
	}
	_, err := l.db.conn(ctx).Exec(ctx, `delete from logs where log_id = any($1)`, logIDs)
	return errs.Wrap(err)
}

func (l *LogStore) Get(ctx context.Context, logIDs []string, userID string) ([]*model.Log, error) {
	if len(logIDs) == 0 {
		return nil, nil
	}
	var rs pgx.Rows
	var err error
	if userID == "" {
		rs, err = l.db.conn(ctx).Query(ctx, logSelectSQL+` where log_id = any($1)`, logIDs)
	} else {
		rs, err = l.db.conn(ctx).Query(ctx, logSelectSQL+` where log_id = any($1) and user_id=$2`, logIDs, userID)
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanLogs(rs)
}
