package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aim/aim-server/internal/qr/model"
	"aim/aim-server/pkg/common/servererrs"
	pgdb "aim/aim-server/pkg/common/storage/database/pg"

	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgresInviteRepository 基于 PostgreSQL 的邀请凭证存储。
type PostgresInviteRepository struct {
	db *pgdb.DB
}

func NewPostgresInviteRepository(db *pgdb.DB) *PostgresInviteRepository {
	return &PostgresInviteRepository{db: db}
}

const inviteColumns = `id, code_hash, invite_type, creator_user_id, target_id, expire_at, usage_limit, usage_count, approval_required, status, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInvite(row rowScanner) (*model.InviteCode, error) {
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

func statusError(status model.InviteStatus) error {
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

// xactAdvisoryLock 在事务内按业务键加 PostgreSQL 事务级咨询锁，跨 API 实例串行化个人邀请创建/刷新。
func xactAdvisoryLock(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return errs.Wrap(err)
	}
	return nil
}

func (r *PostgresInviteRepository) GetOrCreateFriendInvite(ctx context.Context, invite *model.InviteCode, nowMs int64) (*model.InviteCode, bool, error) {
	tx, err := r.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	defer tx.Rollback(ctx)
	if err := xactAdvisoryLock(ctx, tx, inviteLockKey(invite.CreatorUserID, invite.InviteType, invite.TargetID)); err != nil {
		return nil, false, err
	}

	rows, err := tx.Query(ctx,
		`select `+inviteColumns+` from im_invite_code
		 where creator_user_id=$1 and invite_type=$2 and target_id=$3 and status=$4
		 order by id desc for update`,
		invite.CreatorUserID, model.InviteTypeFriend, invite.TargetID, model.InviteStatusActive)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	existing, err := scanInviteRows(rows)
	if err != nil {
		return nil, false, err
	}

	var reusable *model.InviteCode
	for _, item := range existing {
		if reusable == nil && item.Available(nowMs) {
			reusable = item
			continue
		}
		// 有效状态但已过期/次数耗尽的历史记录顺手修正状态。
		newStatus := model.InviteStatusExpired
		if item.IsExhausted() {
			newStatus = model.InviteStatusExhausted
		}
		if _, err := tx.Exec(ctx,
			`update im_invite_code set status=$2, updated_at=$3 where id=$1 and status=$4`,
			item.ID, newStatus, nowMs, model.InviteStatusActive); err != nil {
			return nil, false, errs.Wrap(err)
		}
	}
	if reusable != nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, false, errs.Wrap(err)
		}
		return reusable, true, nil
	}

	created, err := insertInvite(ctx, tx, invite)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, errs.Wrap(err)
	}
	return created, false, nil
}

func (r *PostgresInviteRepository) Create(ctx context.Context, invite *model.InviteCode) (*model.InviteCode, error) {
	return insertInvite(ctx, r.db.Pool, invite)
}

func (r *PostgresInviteRepository) ReplaceActiveInvites(ctx context.Context, creatorUserID string, inviteType model.InviteType, targetID string, invite *model.InviteCode, nowMs int64) (int, error) {
	tx, err := r.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, errs.Wrap(err)
	}
	defer tx.Rollback(ctx)
	if err := xactAdvisoryLock(ctx, tx, inviteLockKey(creatorUserID, inviteType, targetID)); err != nil {
		return 0, err
	}

	tag, err := tx.Exec(ctx,
		`update im_invite_code set status=$4, updated_at=$5
		 where creator_user_id=$1 and invite_type=$2 and target_id=$3 and status=$6`,
		creatorUserID, inviteType, targetID, model.InviteStatusRevoked, nowMs, model.InviteStatusActive)
	if err != nil {
		return 0, errs.Wrap(err)
	}
	created, err := insertInvite(ctx, tx, invite)
	if err != nil {
		return 0, err
	}
	invite.ID = created.ID
	invite.CreatedAt = created.CreatedAt
	invite.UpdatedAt = created.UpdatedAt
	invite.Status = created.Status
	if err := tx.Commit(ctx); err != nil {
		return 0, errs.Wrap(err)
	}
	return int(tag.RowsAffected()), nil
}

func (r *PostgresInviteRepository) FindByCodeHash(ctx context.Context, codeHash string) (*model.InviteCode, error) {
	inv, err := scanInvite(r.db.Pool.QueryRow(ctx,
		`select `+inviteColumns+` from im_invite_code where code_hash=$1`, codeHash))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, servererrs.ErrInviteNotFound.Wrap()
		}
		return nil, errs.Wrap(err)
	}
	return inv, nil
}

func (r *PostgresInviteRepository) MarkExpired(ctx context.Context, id int64, nowMs int64) error {
	_, err := r.db.Pool.Exec(ctx,
		`update im_invite_code set status=$2, updated_at=$3 where id=$1 and status=$4`,
		id, model.InviteStatusExpired, nowMs, model.InviteStatusActive)
	return errs.Wrap(err)
}

func (r *PostgresInviteRepository) Revoke(ctx context.Context, id int64, creatorUserID string, nowMs int64) (*model.InviteCode, error) {
	tx, err := r.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer tx.Rollback(ctx)

	invite, err := scanInvite(tx.QueryRow(ctx,
		`select `+inviteColumns+` from im_invite_code where id=$1 for update`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, servererrs.ErrInviteNotFound.Wrap()
		}
		return nil, errs.Wrap(err)
	}
	if invite.CreatorUserID != creatorUserID {
		return nil, servererrs.ErrInviteNoPermission.Wrap()
	}
	if invite.Status != model.InviteStatusRevoked {
		invite.Status = model.InviteStatusRevoked
		invite.UpdatedAt = nowMs
		if _, err := tx.Exec(ctx,
			`update im_invite_code set status=$2, updated_at=$3 where id=$1`,
			invite.ID, invite.Status, invite.UpdatedAt); err != nil {
			return nil, errs.Wrap(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, errs.Wrap(err)
	}
	return invite, nil
}

func (r *PostgresInviteRepository) ReserveUsage(ctx context.Context, codeHash, userID, action string, nowMs int64) (*ReserveResult, error) {
	tx, err := r.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer tx.Rollback(ctx)

	invite, err := scanInvite(tx.QueryRow(ctx,
		`select `+inviteColumns+` from im_invite_code where code_hash=$1 for update`, codeHash))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, servererrs.ErrInviteNotFound.Wrap()
		}
		return nil, errs.Wrap(err)
	}
	if invite.Status != model.InviteStatusActive {
		return nil, statusError(invite.Status)
	}
	if invite.IsExpired(nowMs) {
		if _, err := tx.Exec(ctx,
			`update im_invite_code set status=$2, updated_at=$3 where id=$1`,
			invite.ID, model.InviteStatusExpired, nowMs); err != nil {
			return nil, errs.Wrap(err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, errs.Wrap(err)
		}
		return nil, servererrs.ErrInviteExpired.Wrap()
	}
	if invite.IsExhausted() {
		if _, err := tx.Exec(ctx,
			`update im_invite_code set status=$2, updated_at=$3 where id=$1`,
			invite.ID, model.InviteStatusExhausted, nowMs); err != nil {
			return nil, errs.Wrap(err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, errs.Wrap(err)
		}
		return nil, servererrs.ErrInviteExhausted.Wrap()
	}

	invite.UsageCount++
	if invite.UsageLimit > 0 && invite.UsageCount >= invite.UsageLimit {
		invite.Status = model.InviteStatusExhausted
	}
	invite.UpdatedAt = nowMs
	if _, err := tx.Exec(ctx,
		`update im_invite_code set usage_count=$2, status=$3, updated_at=$4 where id=$1`,
		invite.ID, invite.UsageCount, invite.Status, invite.UpdatedAt); err != nil {
		return nil, errs.Wrap(err)
	}

	var usageID int64
	if err := tx.QueryRow(ctx,
		`insert into im_invite_usage(invite_id, code_hash, user_id, action, business_id, status, created_at, updated_at)
		 values($1,$2,$3,$4,'',$5,$6,$7) returning id`,
		invite.ID, codeHash, userID, action, model.InviteUsagePending, nowMs, nowMs).Scan(&usageID); err != nil {
		return nil, errs.Wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, errs.Wrap(err)
	}
	return &ReserveResult{Invite: invite, UsageID: usageID}, nil
}

func (r *PostgresInviteRepository) CompleteUsage(ctx context.Context, usageID int64, businessID string, nowMs int64) error {
	_, err := r.db.Pool.Exec(ctx,
		`update im_invite_usage set status=$2, business_id=$3, updated_at=$4 where id=$1 and status=$5`,
		usageID, model.InviteUsageSucceeded, businessID, nowMs, model.InviteUsagePending)
	return errs.Wrap(err)
}

func (r *PostgresInviteRepository) RefundUsage(ctx context.Context, usageID int64, nowMs int64) error {
	tx, err := r.db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return errs.Wrap(err)
	}
	defer tx.Rollback(ctx)

	var inviteID int64
	var status model.InviteUsageStatus
	if err := tx.QueryRow(ctx,
		`select invite_id, status from im_invite_usage where id=$1 for update`, usageID).Scan(&inviteID, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return errs.Wrap(err)
	}
	if status != model.InviteUsagePending {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx,
		`update im_invite_usage set status=$2, updated_at=$3 where id=$1`,
		usageID, model.InviteUsageRefunded, nowMs); err != nil {
		return errs.Wrap(err)
	}

	var invStatus model.InviteStatus
	var usageCount, usageLimit int
	if err := tx.QueryRow(ctx,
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
	if _, err := tx.Exec(ctx,
		`update im_invite_code set usage_count=$2, status=$3, updated_at=$4 where id=$1`,
		inviteID, usageCount, invStatus, nowMs); err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(tx.Commit(ctx))
}

func (r *PostgresInviteRepository) List(ctx context.Context, filter ListFilter) (int64, []*model.InviteCode, error) {
	var conds []string
	args := []any{filter.CreatorUserID}
	conds = append(conds, "creator_user_id=$1")
	if filter.InviteType != nil {
		args = append(args, *filter.InviteType)
		conds = append(conds, "invite_type=$"+itoa(len(args)))
	}
	if filter.Status != nil {
		args = append(args, *filter.Status)
		conds = append(conds, "status=$"+itoa(len(args)))
	}
	where := " where " + strings.Join(conds, " and ")

	var total int64
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from im_invite_code`+where, args...).Scan(&total); err != nil {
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
		` order by created_at desc, id desc limit $` + itoa(len(args)-1) + ` offset $` + itoa(len(args))
	rows, err := r.db.Pool.Query(ctx, query, args...)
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
func (r *PostgresInviteRepository) IsGroupBanned(ctx context.Context, groupID, userID string) (bool, error) {
	var banned bool
	if err := r.db.Pool.QueryRow(ctx,
		`select exists(select 1 from im_group_ban where group_id=$1 and user_id=$2)`,
		groupID, userID).Scan(&banned); err != nil {
		return false, errs.Wrap(err)
	}
	return banned, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
