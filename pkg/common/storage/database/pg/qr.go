package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"

	"github.com/aim-im/aim-tools/db/tx"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// InviteStore 是 database.Invite 的 PostgreSQL 实现。
type InviteStore struct {
	db *DB
	tx tx.Tx
}

func NewInvite(db *DB) database.Invite {
	return &InviteStore{db: db, tx: db.NewTx()}
}

const inviteColumns = `id, code_hash, invite_type, creator_user_id, target_id, expire_at, usage_limit, usage_count, approval_required, status, created_at, updated_at`

type inviteRowScanner interface {
	Scan(dest ...any) error
}

func scanInvite(row inviteRowScanner) (*model.InviteCode, error) {
	var inv model.InviteCode
	if err := row.Scan(
		&inv.ID, &inv.CodeHash, &inv.InviteType, &inv.CreatorUserID, &inv.TargetID,
		&inv.ExpireAt, &inv.UsageLimit, &inv.UsageCount, &inv.ApprovalRequired,
		&inv.Status, &inv.CreatedAt, &inv.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &inv, nil
}

func scanInviteRows(rows pgx.Rows) ([]*model.InviteCode, error) {
	defer rows.Close()
	var out []*model.InviteCode
	for rows.Next() {
		inv, err := scanInvite(rows)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, errs.Wrap(err)
	}
	return out, nil
}

func insertInvite(ctx context.Context, exec interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, invite *model.InviteCode) (*model.InviteCode, error) {
	row := exec.QueryRow(ctx,
		`insert into im_invite_code(code_hash, invite_type, creator_user_id, target_id, expire_at, usage_limit,
			usage_count, approval_required, status, created_at, updated_at)
		 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		 returning `+inviteColumns,
		invite.CodeHash, invite.InviteType, invite.CreatorUserID, invite.TargetID, invite.ExpireAt,
		invite.UsageLimit, invite.UsageCount, invite.ApprovalRequired, invite.Status, invite.CreatedAt, invite.UpdatedAt)
	created, err := scanInvite(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, servererrs.ErrDuplicateKey.Wrap()
		}
		return nil, errs.Wrap(err)
	}
	return created, nil
}

func inviteStatusError(status model.InviteStatus) error {
	switch status {
	case model.InviteStatusRevoked:
		return servererrs.ErrInviteRevoked.Wrap()
	case model.InviteStatusExpired:
		return servererrs.ErrInviteExpired.Wrap()
	case model.InviteStatusExhausted:
		return servererrs.ErrInviteExhausted.Wrap()
	default:
		return servererrs.ErrInviteNotFound.Wrap()
	}
}

func inviteLockKey(creatorUserID string, inviteType model.InviteType, targetID string) string {
	return fmt.Sprintf("qr:invite:%s:%d:%s", creatorUserID, inviteType, targetID)
}

// lockInvite 在事务内按业务键加 PostgreSQL 事务级咨询锁，跨实例串行化个人邀请创建/刷新。
func (q *InviteStore) lockInvite(ctx context.Context, key string) error {
	if _, err := q.db.conn(ctx).Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return errs.Wrap(err)
	}
	return nil
}

func (q *InviteStore) GetOrCreateFriendInvite(ctx context.Context, invite *model.InviteCode, nowMs int64) (*model.InviteCode, bool, error) {
	var (
		result  *model.InviteCode
		reused  bool
		updated []struct {
			id     int64
			status model.InviteStatus
		}
	)
	err := q.tx.Transaction(ctx, func(ctx context.Context) error {
		if err := q.lockInvite(ctx, inviteLockKey(invite.CreatorUserID, invite.InviteType, invite.TargetID)); err != nil {
			return err
		}
		rows, err := q.db.conn(ctx).Query(ctx,
			`select `+inviteColumns+` from im_invite_code
			 where creator_user_id=$1 and invite_type=$2 and target_id=$3 and status=$4
			 order by id desc for update`,
			invite.CreatorUserID, model.InviteTypeFriend, invite.TargetID, model.InviteStatusActive)
		if err != nil {
			return errs.Wrap(err)
		}
		existing, err := scanInviteRows(rows)
		if err != nil {
			return err
		}
		for _, item := range existing {
			if result == nil && item.Available(nowMs) {
				result = item
				reused = true
				continue
			}
			// 有效状态但已过期/次数耗尽的历史记录顺手修正状态。
			newStatus := model.InviteStatusExpired
			if item.IsExhausted() {
				newStatus = model.InviteStatusExhausted
			}
			updated = append(updated, struct {
				id     int64
				status model.InviteStatus
			}{id: item.ID, status: newStatus})
		}
		for _, item := range updated {
			if _, err := q.db.conn(ctx).Exec(ctx,
				`update im_invite_code set status=$2, updated_at=$3 where id=$1 and status=$4`,
				item.id, item.status, nowMs, model.InviteStatusActive); err != nil {
				return errs.Wrap(err)
			}
		}
		if result != nil {
			return nil
		}
		created, err := insertInvite(ctx, q.db.conn(ctx), invite)
		if err != nil {
			return err
		}
		result = created
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return result, reused, nil
}

func (q *InviteStore) Create(ctx context.Context, invite *model.InviteCode) (*model.InviteCode, error) {
	return insertInvite(ctx, q.db.conn(ctx), invite)
}

func (q *InviteStore) ReplaceActiveInvites(ctx context.Context, creatorUserID string, inviteType model.InviteType, targetID string, invite *model.InviteCode, nowMs int64) (int, error) {
	revoked := 0
	err := q.tx.Transaction(ctx, func(ctx context.Context) error {
		if err := q.lockInvite(ctx, inviteLockKey(creatorUserID, inviteType, targetID)); err != nil {
			return err
		}
		tag, err := q.db.conn(ctx).Exec(ctx,
			`update im_invite_code set status=$4, updated_at=$5
			 where creator_user_id=$1 and invite_type=$2 and target_id=$3 and status=$6`,
			creatorUserID, inviteType, targetID, model.InviteStatusRevoked, nowMs, model.InviteStatusActive)
		if err != nil {
			return errs.Wrap(err)
		}
		revoked = int(tag.RowsAffected())
		created, err := insertInvite(ctx, q.db.conn(ctx), invite)
		if err != nil {
			return err
		}
		invite.ID = created.ID
		invite.CreatedAt = created.CreatedAt
		invite.UpdatedAt = created.UpdatedAt
		invite.Status = created.Status
		return nil
	})
	if err != nil {
		return 0, err
	}
	return revoked, nil
}

func (q *InviteStore) FindByCodeHash(ctx context.Context, codeHash string) (*model.InviteCode, error) {
	inv, err := scanInvite(q.db.conn(ctx).QueryRow(ctx,
		`select `+inviteColumns+` from im_invite_code where code_hash=$1`, codeHash))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, servererrs.ErrInviteNotFound.Wrap()
		}
		return nil, errs.Wrap(err)
	}
	return inv, nil
}

func (q *InviteStore) MarkExpired(ctx context.Context, id int64, nowMs int64) error {
	_, err := q.db.conn(ctx).Exec(ctx,
		`update im_invite_code set status=$2, updated_at=$3 where id=$1 and status=$4`,
		id, model.InviteStatusExpired, nowMs, model.InviteStatusActive)
	return errs.Wrap(err)
}

func (q *InviteStore) Revoke(ctx context.Context, id int64, creatorUserID string, nowMs int64) (*model.InviteCode, error) {
	var result *model.InviteCode
	err := q.tx.Transaction(ctx, func(ctx context.Context) error {
		invite, err := scanInvite(q.db.conn(ctx).QueryRow(ctx,
			`select `+inviteColumns+` from im_invite_code where id=$1 for update`, id))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return servererrs.ErrInviteNotFound.Wrap()
			}
			return errs.Wrap(err)
		}
		if invite.CreatorUserID != creatorUserID {
			return servererrs.ErrInviteNoPermission.Wrap()
		}
		if invite.Status != model.InviteStatusRevoked {
			invite.Status = model.InviteStatusRevoked
			invite.UpdatedAt = nowMs
			if _, err := q.db.conn(ctx).Exec(ctx,
				`update im_invite_code set status=$2, updated_at=$3 where id=$1`,
				invite.ID, invite.Status, invite.UpdatedAt); err != nil {
				return errs.Wrap(err)
			}
		}
		result = invite
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (q *InviteStore) ReserveUsage(ctx context.Context, codeHash, userID, action string, nowMs int64) (*database.InviteReserveResult, error) {
	var (
		result       *database.InviteReserveResult
		markStatus   model.InviteStatus
		markInviteID int64
	)
	err := q.tx.Transaction(ctx, func(ctx context.Context) error {
		invite, err := scanInvite(q.db.conn(ctx).QueryRow(ctx,
			`select `+inviteColumns+` from im_invite_code where code_hash=$1 for update`, codeHash))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return servererrs.ErrInviteNotFound.Wrap()
			}
			return errs.Wrap(err)
		}
		if invite.Status != model.InviteStatusActive {
			return inviteStatusError(invite.Status)
		}
		if invite.IsExpired(nowMs) {
			markInviteID, markStatus = invite.ID, model.InviteStatusExpired
			return servererrs.ErrInviteExpired.Wrap()
		}
		if invite.IsExhausted() {
			markInviteID, markStatus = invite.ID, model.InviteStatusExhausted
			return servererrs.ErrInviteExhausted.Wrap()
		}

		invite.UsageCount++
		if invite.UsageLimit > 0 && invite.UsageCount >= invite.UsageLimit {
			invite.Status = model.InviteStatusExhausted
		}
		invite.UpdatedAt = nowMs
		if _, err := q.db.conn(ctx).Exec(ctx,
			`update im_invite_code set usage_count=$2, status=$3, updated_at=$4 where id=$1`,
			invite.ID, invite.UsageCount, invite.Status, invite.UpdatedAt); err != nil {
			return errs.Wrap(err)
		}

		var usageID int64
		if err := q.db.conn(ctx).QueryRow(ctx,
			`insert into im_invite_usage(invite_id, code_hash, user_id, action, business_id, status, created_at, updated_at)
			 values($1,$2,$3,$4,'',$5,$6,$7) returning id`,
			invite.ID, codeHash, userID, action, model.InviteUsagePending, nowMs, nowMs).Scan(&usageID); err != nil {
			return errs.Wrap(err)
		}
		result = &database.InviteReserveResult{Invite: invite, UsageID: usageID}
		return nil
	})
	if err != nil {
		if markInviteID > 0 {
			// 事务因校验失败回滚后，单独持久化过期/耗尽状态，保持查询语义一致。
			_, _ = q.db.conn(ctx).Exec(ctx,
				`update im_invite_code set status=$2, updated_at=$3 where id=$1 and status=$4`,
				markInviteID, markStatus, nowMs, model.InviteStatusActive)
		}
		return nil, err
	}
	return result, nil
}

func (q *InviteStore) CompleteUsage(ctx context.Context, usageID int64, businessID string, nowMs int64) error {
	_, err := q.db.conn(ctx).Exec(ctx,
		`update im_invite_usage set status=$2, business_id=$3, updated_at=$4 where id=$1 and status=$5`,
		usageID, model.InviteUsageSucceeded, businessID, nowMs, model.InviteUsagePending)
	return errs.Wrap(err)
}

func (q *InviteStore) RefundUsage(ctx context.Context, usageID int64, nowMs int64) error {
	return q.tx.Transaction(ctx, func(ctx context.Context) error {
		var inviteID int64
		var status model.InviteUsageStatus
		if err := q.db.conn(ctx).QueryRow(ctx,
			`select invite_id, status from im_invite_usage where id=$1 for update`, usageID).Scan(&inviteID, &status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return errs.Wrap(err)
		}
		if status != model.InviteUsagePending {
			return nil
		}
		if _, err := q.db.conn(ctx).Exec(ctx,
			`update im_invite_usage set status=$2, updated_at=$3 where id=$1`,
			usageID, model.InviteUsageRefunded, nowMs); err != nil {
			return errs.Wrap(err)
		}

		var invStatus model.InviteStatus
		var usageCount, usageLimit int
		if err := q.db.conn(ctx).QueryRow(ctx,
			`select status, usage_count, usage_limit from im_invite_code where id=$1 for update`, inviteID).
			Scan(&invStatus, &usageCount, &usageLimit); err != nil {
			return errs.Wrap(err)
		}
		if usageCount > 0 {
			usageCount--
		}
		if invStatus == model.InviteStatusExhausted && (usageLimit == 0 || usageCount < usageLimit) {
			invStatus = model.InviteStatusActive
		}
		if _, err := q.db.conn(ctx).Exec(ctx,
			`update im_invite_code set usage_count=$2, status=$3, updated_at=$4 where id=$1`,
			inviteID, usageCount, invStatus, nowMs); err != nil {
			return errs.Wrap(err)
		}
		return nil
	})
}

func (q *InviteStore) List(ctx context.Context, filter database.InviteListFilter) (int64, []*model.InviteCode, error) {
	var conds []string
	args := []any{filter.CreatorUserID}
	conds = append(conds, "creator_user_id=$1")
	if filter.InviteType != nil {
		args = append(args, *filter.InviteType)
		conds = append(conds, "invite_type=$"+strconv.Itoa(len(args)))
	}
	if filter.Status != nil {
		args = append(args, *filter.Status)
		conds = append(conds, "status=$"+strconv.Itoa(len(args)))
	}
	where := " where " + strings.Join(conds, " and ")

	var total int64
	if err := q.db.conn(ctx).QueryRow(ctx, `select count(*) from im_invite_code`+where, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	query := `select ` + inviteColumns + ` from im_invite_code` + where +
		` order by created_at desc, id desc limit $` + strconv.Itoa(len(args)-1) + ` offset $` + strconv.Itoa(len(args))
	rows, err := q.db.conn(ctx).Query(ctx, query, args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	list, err := scanInviteRows(rows)
	if err != nil {
		return 0, nil, err
	}
	return total, list, nil
}

// IsGroupBanned 查询用户是否在群封禁名单中。
func (q *InviteStore) IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error) {
	var banned bool
	if err := q.db.conn(ctx).QueryRow(ctx,
		`select exists(select 1 from im_group_ban where group_id=$1 and user_id=$2)`,
		groupID, userID).Scan(&banned); err != nil {
		return false, errs.Wrap(err)
	}
	return banned, nil
}
