package pg

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aim-im/aim-server/v3/pkg/common/storage/database"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/errs"
)

type VersionLogStore struct {
	db *DB
}

func NewVersionLog(db *DB) database.VersionLog {
	return &VersionLogStore{db: db}
}

func (v *VersionLogStore) ensure(ctx context.Context, dID string, now time.Time) error {
	_, err := v.db.conn(ctx).Exec(ctx,
		`insert into version_logs(d_id, version, deleted, log_len, logs, last_update) values($1,1,0,0,'[]'::jsonb,$2)
		 on conflict (d_id) do nothing`, dID, now)
	return errs.Wrap(err)
}

func (v *VersionLogStore) IncrVersion(ctx context.Context, dId string, eIds []string, state int32) error {
	if len(eIds) == 0 {
		return nil
	}
	now := time.Now()
	if err := v.ensure(ctx, dId, now); err != nil {
		return err
	}
	tx, err := v.db.begin(ctx)
	if err != nil {
		return errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		version  uint
		logsJSON []byte
	)
	if err := tx.QueryRow(ctx, `select version, logs from version_logs where d_id=$1 for update`, dId).
		Scan(&version, &logsJSON); err != nil {
		return errs.Wrap(err)
	}
	var logs []model.VersionLogElem
	if len(logsJSON) > 0 {
		if err := json.Unmarshal(logsJSON, &logs); err != nil {
			return errs.Wrap(err)
		}
	}
	newVersion := version + 1
	remove := make(map[string]bool, len(eIds))
	for _, id := range eIds {
		remove[id] = true
	}
	kept := make([]model.VersionLogElem, 0, len(logs)+len(eIds))
	for _, l := range logs {
		if !remove[l.EID] {
			kept = append(kept, l)
		}
	}
	for _, id := range eIds {
		kept = append(kept, model.VersionLogElem{EID: id, State: state, Version: newVersion, LastUpdate: now})
	}
	b, _ := json.Marshal(kept)
	if _, err := tx.Exec(ctx,
		`update version_logs set version=$2, logs=$3::jsonb, log_len=$4, last_update=$5 where d_id=$1`,
		dId, newVersion, string(b), len(kept), now); err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(tx.Commit(ctx))
}

func (v *VersionLogStore) load(ctx context.Context, dId string) (*model.VersionLog, error) {
	var (
		version  uint
		deleted  uint
		logsJSON []byte
		lastUpd  time.Time
	)
	err := v.db.conn(ctx).QueryRow(ctx, `select version, deleted, logs, last_update from version_logs where d_id=$1`, dId).
		Scan(&version, &deleted, &logsJSON, &lastUpd)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	vl := &model.VersionLog{DID: dId, Version: version, Deleted: deleted, LastUpdate: lastUpd}
	if len(logsJSON) > 0 {
		if err := json.Unmarshal(logsJSON, &vl.Logs); err != nil {
			return nil, errs.Wrap(err)
		}
	}
	vl.LogLen = len(vl.Logs)
	return vl, nil
}

func (v *VersionLogStore) FindChangeLog(ctx context.Context, dId string, version uint, limit int) (*model.VersionLog, error) {
	if err := v.ensure(ctx, dId, time.Now()); err != nil {
		return nil, err
	}
	vl, err := v.load(ctx, dId)
	if err != nil {
		return nil, err
	}
	if version == 0 && limit == 0 {
		return vl, nil
	}
	if vl.Version < version || vl.Deleted >= version {
		vl.Logs = nil
		vl.LogLen = 0
		return vl, nil
	}
	all := vl.Logs
	vl.LogLen = len(all)
	filtered := make([]model.VersionLogElem, 0, len(all))
	for _, l := range all {
		if l.Version > version {
			filtered = append(filtered, l)
		}
	}
	if limit <= 0 {
		vl.Logs = filtered
		vl.LogLen = len(filtered)
		return vl, nil
	}
	if len(filtered) > limit {
		vl.Logs = nil
		vl.LogLen = len(filtered)
	} else {
		vl.Logs = filtered
		vl.LogLen = len(filtered)
	}
	return vl, nil
}

func (v *VersionLogStore) BatchFindChangeLog(ctx context.Context, dIds []string, versions []uint, limits []int) ([]*model.VersionLog, error) {
	out := make([]*model.VersionLog, 0, len(dIds))
	for i := range dIds {
		lim := 0
		if i < len(limits) {
			lim = limits[i]
		}
		vl, err := v.FindChangeLog(ctx, dIds[i], versions[i], lim)
		if err != nil {
			return nil, err
		}
		out = append(out, vl)
	}
	return out, nil
}

func (v *VersionLogStore) DeleteAfterUnchangedLog(ctx context.Context, deadline time.Time) error {
	_, err := v.db.conn(ctx).Exec(ctx, `delete from version_logs where last_update < $1`, deadline)
	return errs.Wrap(err)
}

func (v *VersionLogStore) Delete(ctx context.Context, dId string) error {
	_, err := v.db.conn(ctx).Exec(ctx, `delete from version_logs where d_id=$1`, dId)
	return errs.Wrap(err)
}
