package pg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/model"
	"github.com/jackc/pgx/v5"
)

// AccountStore 是账号状态、封禁记录与管理员会话查询的 PostgreSQL 访问层。
// 账号状态字段位于 im_user，历史与审计位于 im_user_ban_record。
type AccountStore struct {
	db *DB
}

func NewAccountStore(db *DB) *AccountStore { return &AccountStore{db: db} }

// DisableUserParams 是禁用一个用户的持久化参数。
type DisableUserParams struct {
	UserID          string
	OperatorAdminID string
	Reason          string
	BanType         string
	ExpireAt        *time.Time
	RequestID       string
	Source          string
	Now             time.Time
}

// AccountOperationResult 表示一次管理操作落库后的记录与幂等状态。
type AccountOperationResult struct {
	Record  *model.UserBanRecord
	Changed bool
}

func newAccountRecordID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败极罕见；退回纳秒时间戳保证仍可落库，不阻断安全操作。
		return fmt.Sprintf("ban_%d", time.Now().UnixNano())
	}
	return "ban_" + hex.EncodeToString(b)
}

const banRecordColumns = `id, operation_id, request_id, user_id, target_user_id, operator_admin_id,
	operation_type, reason, ban_type, start_at, expire_at, status, before_status, after_status,
	operation_time, operation_result, failure_reason, source, released_at, released_by,
	release_reason, created_at, updated_at`

func scanBanRecord(row pgx.Row) (*model.UserBanRecord, error) {
	v := &model.UserBanRecord{}
	err := row.Scan(&v.ID, &v.OperationID, &v.RequestID, &v.UserID, &v.TargetUserID, &v.OperatorAdminID,
		&v.OperationType, &v.Reason, &v.BanType, &v.StartAt, &v.ExpireAt, &v.Status, &v.BeforeStatus,
		&v.AfterStatus, &v.OperationTime, &v.OperationResult, &v.FailureReason, &v.Source, &v.ReleasedAt,
		&v.ReleasedBy, &v.ReleaseReason, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("account store: scan ban record: %w", err)
	}
	return v, nil
}

// GetAccountStatus 读取账号状态（供统一 Guard 与管理 API 使用）。
func (s *AccountStore) GetAccountStatus(ctx context.Context, userID string) (*model.UserAccount, error) {
	v := &model.UserAccount{}
	err := s.db.Pool.QueryRow(ctx, `
		SELECT user_id, nickname, face_url, account_status, account_disabled_at,
		       account_disabled_until, account_disabled_reason, account_disabled_by,
		       app_manager_level
		  FROM im_user WHERE user_id = $1`, userID).Scan(
		&v.UserID, &v.Nickname, &v.FaceURL, &v.Status, &v.DisabledAt, &v.DisabledUntil,
		&v.Reason, &v.DisabledBy, &v.AppManagerLevel)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrAccountNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("account store: get account status: %w", err)
	}
	return v, nil
}

// DisableUser 在同一事务中锁定 im_user、写入正式状态与 disable 审计记录。
// 已处于有效禁用状态或同 request_id 重试时返回已有记录，Changed=false，供上层继续幂等清理。
func (s *AccountStore) DisableUser(ctx context.Context, p DisableUserParams) (*AccountOperationResult, error) {
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("account store: begin disable: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if p.RequestID != "" {
		existing, err := scanBanRecord(tx.QueryRow(ctx, `SELECT `+banRecordColumns+`
			FROM im_user_ban_record
			WHERE request_id = $1 LIMIT 1`, p.RequestID))
		if err == nil {
			if existing.OperationType != model.BanOperationDisable || existing.UserID != p.UserID {
				return nil, fmt.Errorf("%w: disable request_id belongs to another operation or user", model.ErrRequestIDConflict)
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return &AccountOperationResult{Record: existing, Changed: false}, nil
		}
		if !errors.Is(err, model.ErrNotFound) {
			return nil, err
		}
	}

	var (
		status int16
		until  *time.Time
		level  int64
		userID string
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id, account_status, account_disabled_until, app_manager_level
		  FROM im_user WHERE user_id = $1 FOR UPDATE`, p.UserID).Scan(&userID, &status, &until, &level)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrAccountNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("account store: lock user: %w", err)
	}
	if status == model.AccountStatusDeleted {
		return nil, model.ErrAccountDeleted
	}
	// 已有效禁用：返回现有 active 记录，不重复写入封禁历史。
	if status == model.AccountStatusDisabled && (until == nil || until.After(now)) {
		active, err := scanBanRecord(tx.QueryRow(ctx, `SELECT `+banRecordColumns+`
			FROM im_user_ban_record
			WHERE user_id = $1 AND operation_type = $2 AND status = $3
			ORDER BY operation_time DESC LIMIT 1`, p.UserID, model.BanOperationDisable, model.BanStatusActive))
		if err != nil && !errors.Is(err, model.ErrNotFound) {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &AccountOperationResult{Record: active, Changed: false}, nil
	}

	// 旧临时封禁已过期但 cron 尚未收敛时，先关闭旧 active 记录，避免与新封禁并存。
	if status == model.AccountStatusDisabled && until != nil && !until.After(now) {
		if _, err := tx.Exec(ctx, `
			UPDATE im_user_ban_record
			   SET status = $3, updated_at = $4
			 WHERE user_id = $1 AND operation_type = $2 AND status = $5
			   AND expire_at IS NOT NULL AND expire_at <= $4`,
			p.UserID, model.BanOperationDisable, model.BanStatusExpired, now, model.BanStatusActive); err != nil {
			return nil, fmt.Errorf("account store: close stale expired ban: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE im_user
		   SET account_status = $2,
		       account_disabled_at = $3,
		       account_disabled_until = $4,
		       account_disabled_reason = $5,
		       account_disabled_by = $6,
		       update_time = now()
		 WHERE user_id = $1`, p.UserID, model.AccountStatusDisabled, now, p.ExpireAt, p.Reason, p.OperatorAdminID); err != nil {
		return nil, fmt.Errorf("account store: update user disabled: %w", err)
	}

	rec := &model.UserBanRecord{
		ID:              newAccountRecordID(),
		OperationID:     newAccountRecordID(),
		RequestID:       p.RequestID,
		UserID:          p.UserID,
		TargetUserID:    p.UserID,
		OperatorAdminID: p.OperatorAdminID,
		OperationType:   model.BanOperationDisable,
		Reason:          p.Reason,
		BanType:         p.BanType,
		StartAt:         &now,
		ExpireAt:        p.ExpireAt,
		Status:          model.BanStatusActive,
		BeforeStatus:    model.AccountStatusNormal,
		AfterStatus:     model.AccountStatusDisabled,
		OperationTime:   now,
		OperationResult: model.BanResultPending,
		Source:          p.Source,
	}
	if rec.Source == "" {
		rec.Source = "admin_api"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO im_user_ban_record(
		id, operation_id, request_id, user_id, target_user_id, operator_admin_id, operation_type,
		reason, ban_type, start_at, expire_at, status, before_status, after_status, operation_time,
		operation_result, failure_reason, source, created_at, updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,'',$17,now(),now())`,
		rec.ID, rec.OperationID, rec.RequestID, rec.UserID, rec.TargetUserID, rec.OperatorAdminID,
		rec.OperationType, rec.Reason, rec.BanType, rec.StartAt, rec.ExpireAt, rec.Status,
		rec.BeforeStatus, rec.AfterStatus, rec.OperationTime, rec.OperationResult, rec.Source); err != nil {
		return nil, fmt.Errorf("account store: insert disable record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("account store: commit disable: %w", err)
	}
	return &AccountOperationResult{Record: rec, Changed: true}, nil
}

// EnableUser 解除账号禁用：标记原 disable 记录为 revoked（保留历史），写入 enable 审计记录。
func (s *AccountStore) EnableUser(ctx context.Context, userID, operatorAdminID, reason, requestID string, now time.Time) (*AccountOperationResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("account store: begin enable: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if requestID != "" {
		existing, err := scanBanRecord(tx.QueryRow(ctx, `SELECT `+banRecordColumns+`
			FROM im_user_ban_record
			WHERE request_id = $1 LIMIT 1`, requestID))
		if err == nil {
			if existing.OperationType != model.BanOperationEnable || existing.UserID != userID {
				return nil, fmt.Errorf("%w: enable request_id belongs to another operation or user", model.ErrRequestIDConflict)
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return &AccountOperationResult{Record: existing, Changed: false}, nil
		}
		if !errors.Is(err, model.ErrNotFound) {
			return nil, err
		}
	}

	var status int16
	var until *time.Time
	err = tx.QueryRow(ctx, `SELECT account_status, account_disabled_until FROM im_user WHERE user_id = $1 FOR UPDATE`, userID).Scan(&status, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrAccountNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("account store: lock user for enable: %w", err)
	}
	if status == model.AccountStatusDeleted {
		return nil, model.ErrAccountDeleted
	}
	if status != model.AccountStatusDisabled {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &AccountOperationResult{Changed: false}, nil
	}

	// 找到生效中的封禁记录并保留完整历史。
	var activeID, activeReason, activeBanType string
	var activeStart, activeExpire *time.Time
	_ = tx.QueryRow(ctx, `SELECT id, reason, ban_type, start_at, expire_at
		FROM im_user_ban_record
		WHERE user_id = $1 AND operation_type = $2 AND status = $3
		ORDER BY operation_time DESC LIMIT 1 FOR UPDATE`,
		userID, model.BanOperationDisable, model.BanStatusActive).Scan(&activeID, &activeReason, &activeBanType, &activeStart, &activeExpire)

	if activeID != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE im_user_ban_record
			   SET status = $2, released_at = $3, released_by = $4, release_reason = $5, updated_at = $3
			 WHERE id = $1`, activeID, model.BanStatusRevoked, now, operatorAdminID, reason); err != nil {
			return nil, fmt.Errorf("account store: release active ban: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE im_user
		   SET account_status = $2, account_disabled_at = NULL, account_disabled_until = NULL,
		       account_disabled_reason = '', account_disabled_by = '', update_time = now()
		 WHERE user_id = $1`, userID, model.AccountStatusNormal); err != nil {
		return nil, fmt.Errorf("account store: update user normal: %w", err)
	}

	rec := &model.UserBanRecord{
		ID:              newAccountRecordID(),
		OperationID:     newAccountRecordID(),
		RequestID:       requestID,
		UserID:          userID,
		TargetUserID:    userID,
		OperatorAdminID: operatorAdminID,
		OperationType:   model.BanOperationEnable,
		Reason:          reason,
		BanType:         activeBanType,
		StartAt:         activeStart,
		ExpireAt:        activeExpire,
		Status:          model.BanStatusCompleted,
		BeforeStatus:    model.AccountStatusDisabled,
		AfterStatus:     model.AccountStatusNormal,
		OperationTime:   now,
		OperationResult: model.BanResultPending,
		Source:          "admin_api",
		ReleasedAt:      &now,
		ReleasedBy:      operatorAdminID,
		ReleaseReason:   reason,
	}
	if _, err := tx.Exec(ctx, `INSERT INTO im_user_ban_record(
		id, operation_id, request_id, user_id, target_user_id, operator_admin_id, operation_type,
		reason, ban_type, start_at, expire_at, status, before_status, after_status, operation_time,
		operation_result, failure_reason, source, released_at, released_by, release_reason,
		created_at, updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,'',$17,$18,$19,$20,now(),now())`,
		rec.ID, rec.OperationID, rec.RequestID, rec.UserID, rec.TargetUserID, rec.OperatorAdminID,
		rec.OperationType, rec.Reason, rec.BanType, rec.StartAt, rec.ExpireAt, rec.Status,
		rec.BeforeStatus, rec.AfterStatus, rec.OperationTime, rec.OperationResult, rec.Source,
		rec.ReleasedAt, rec.ReleasedBy, rec.ReleaseReason); err != nil {
		return nil, fmt.Errorf("account store: insert enable record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("account store: commit enable: %w", err)
	}
	return &AccountOperationResult{Record: rec, Changed: true}, nil
}

// CreateAdminOperation 为 force_logout 等不改账号状态的管理动作写入审计记录。
func (s *AccountStore) CreateAdminOperation(ctx context.Context, operationType, userID, operatorAdminID, reason, requestID, source string, now time.Time) (*AccountOperationResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	if source == "" {
		source = "admin_api"
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("account store: begin operation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if requestID != "" {
		existing, err := scanBanRecord(tx.QueryRow(ctx, `SELECT `+banRecordColumns+`
			FROM im_user_ban_record
			WHERE request_id = $1 LIMIT 1`, requestID))
		if err == nil {
			if existing.OperationType != operationType || existing.UserID != userID {
				return nil, fmt.Errorf("%w: operation request_id belongs to another operation or user", model.ErrRequestIDConflict)
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return &AccountOperationResult{Record: existing, Changed: false}, nil
		}
		if !errors.Is(err, model.ErrNotFound) {
			return nil, err
		}
	}
	var status int16
	err = tx.QueryRow(ctx, `SELECT account_status FROM im_user WHERE user_id = $1`, userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, model.ErrAccountNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("account store: get user for operation: %w", err)
	}
	rec := &model.UserBanRecord{
		ID:              newAccountRecordID(),
		OperationID:     newAccountRecordID(),
		RequestID:       requestID,
		UserID:          userID,
		TargetUserID:    userID,
		OperatorAdminID: operatorAdminID,
		OperationType:   operationType,
		Reason:          reason,
		Status:          model.BanStatusCompleted,
		BeforeStatus:    status,
		AfterStatus:     status,
		OperationTime:   now,
		OperationResult: model.BanResultPending,
		Source:          source,
	}
	if _, err := tx.Exec(ctx, `INSERT INTO im_user_ban_record(
		id, operation_id, request_id, user_id, target_user_id, operator_admin_id, operation_type,
		reason, ban_type, status, before_status, after_status, operation_time, operation_result,
		failure_reason, source, created_at, updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,'',$9,$10,$11,$12,$13,'',$14,now(),now())`,
		rec.ID, rec.OperationID, rec.RequestID, rec.UserID, rec.TargetUserID, rec.OperatorAdminID,
		rec.OperationType, rec.Reason, rec.Status, rec.BeforeStatus, rec.AfterStatus,
		rec.OperationTime, rec.OperationResult, rec.Source); err != nil {
		return nil, fmt.Errorf("account store: insert operation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &AccountOperationResult{Record: rec, Changed: true}, nil
}

// UpdateOperationResult 写入编排结果（success/partial/failed）与失败摘要。
// 审计失败原因只记录模块名/错误摘要，调用方必须确保不包含 Token 等敏感凭证。
func (s *AccountStore) UpdateOperationResult(ctx context.Context, operationID, result, failureReason string, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE im_user_ban_record
		   SET operation_result = $2, failure_reason = $3, updated_at = $4
		 WHERE operation_id = $1`, operationID, result, failureReason, now)
	if err != nil {
		return fmt.Errorf("account store: update operation result: %w", err)
	}
	return nil
}

// ListBanRecords 分页查询封禁与操作历史，支持状态筛选和时间排序。
func (s *AccountStore) ListBanRecords(ctx context.Context, f model.BanRecordFilter) (*model.BanRecordPage, error) {
	page := f.Page
	if page < 1 {
		page = 1
	}
	size := f.PageSize
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	order := "DESC"
	if strings.EqualFold(f.Order, "asc") {
		order = "ASC"
	}
	args := []any{f.UserID}
	where := "user_id = $1"
	if f.Status != "" {
		args = append(args, f.Status)
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	var total int64
	if err := s.db.Pool.QueryRow(ctx, `SELECT count(*) FROM im_user_ban_record WHERE `+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("account store: count ban records: %w", err)
	}
	args = append(args, size, (page-1)*size)
	rows, err := s.db.Pool.Query(ctx, fmt.Sprintf(`SELECT %s FROM im_user_ban_record
		WHERE %s ORDER BY operation_time %s, id %s LIMIT $%d OFFSET $%d`,
		banRecordColumns, where, order, order, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, fmt.Errorf("account store: list ban records: %w", err)
	}
	defer rows.Close()
	items := make([]*model.UserBanRecord, 0)
	for rows.Next() {
		rec, err := scanBanRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &model.BanRecordPage{Total: total, Items: items}, nil
}

// RevokeAllUserSessions 撤销该用户全部有效 auth_session 与 Refresh Token（单事务）。
// 返回被撤销的 session_id，供调用方写入 Access Token 撤销黑名单。
func (s *AccountStore) RevokeAllUserSessions(ctx context.Context, userID, reason string, now time.Time) ([]string, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("account store: begin revoke sessions: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		UPDATE auth_session
		   SET status = 'revoked', revoked_at = $2, revoke_reason = $3
		 WHERE user_id = $1 AND status = 'active'
		 RETURNING id`, userID, now, reason)
	if err != nil {
		return nil, fmt.Errorf("account store: revoke auth sessions: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE auth_refresh_token
		   SET revoked_at = $2, revoke_reason = $3
		 WHERE user_id = $1 AND revoked_at IS NULL`, userID, now, reason); err != nil {
		return nil, fmt.Errorf("account store: revoke refresh tokens: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("account store: commit revoke sessions: %w", err)
	}
	return ids, nil
}

// ListUserSessions 分页查询用户全部登录会话及设备信息（只读、无任何凭证）。
func (s *AccountStore) ListUserSessions(ctx context.Context, userID string, page, pageSize int) (int64, []*model.UserSessionView, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	var total int64
	if err := s.db.Pool.QueryRow(ctx, `SELECT count(*) FROM auth_session WHERE user_id = $1`, userID).Scan(&total); err != nil {
		return 0, nil, fmt.Errorf("account store: count user sessions: %w", err)
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT s.id, s.device_id, COALESCE(d.device_type, ''), COALESCE(d.device_name, ''),
		       COALESCE(d.platform, ''), COALESCE(d.os_version, ''), COALESCE(d.app_version, ''),
		       COALESCE(d.status, ''), s.created_at, d.last_active_at, s.last_refresh_at,
		       s.expires_at, s.status, s.revoked_at, s.revoke_reason
		  FROM auth_session s
		  LEFT JOIN im_device d ON d.device_id = s.device_id
		 WHERE s.user_id = $1
		 ORDER BY s.created_at DESC, s.id DESC
		 LIMIT $2 OFFSET $3`, userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return 0, nil, fmt.Errorf("account store: list user sessions: %w", err)
	}
	defer rows.Close()
	out := make([]*model.UserSessionView, 0)
	for rows.Next() {
		v := &model.UserSessionView{}
		if err := rows.Scan(&v.SessionID, &v.DeviceID, &v.DeviceType, &v.DeviceName, &v.Platform,
			&v.OSVersion, &v.AppVersion, &v.DeviceStatus, &v.LoginAt, &v.LastActiveAt, &v.LastRefreshAt,
			&v.ExpiresAt, &v.SessionStatus, &v.RevokedAt, &v.RevokeReason); err != nil {
			return 0, nil, fmt.Errorf("account store: scan user session: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	return total, out, nil
}

// ExpireUserBans 在一个事务中把到期临时封禁置为 expired，恢复 im_user 正式状态并写 auto_expire 审计记录。
// 使用 FOR UPDATE SKIP LOCKED，多实例并行安全；返回已恢复账号的 user_id 供调用方刷新缓存。
func (s *AccountStore) ExpireUserBans(ctx context.Context, limit int, now time.Time) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("account store: begin expire: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		SELECT id, user_id, operator_admin_id, reason, ban_type, start_at, expire_at, before_status
		  FROM im_user_ban_record
		 WHERE operation_type = $1 AND status = $2 AND expire_at IS NOT NULL AND expire_at <= $3
		 ORDER BY expire_at
		 LIMIT $4
		 FOR UPDATE SKIP LOCKED`,
		model.BanOperationDisable, model.BanStatusActive, now, limit)
	if err != nil {
		return nil, fmt.Errorf("account store: select expired bans: %w", err)
	}
	type expiredRow struct {
		id, userID, operatorID, reason, banType string
		startAt, expireAt                       *time.Time
		before                                  int16
	}
	var list []expiredRow
	for rows.Next() {
		var r expiredRow
		if err := rows.Scan(&r.id, &r.userID, &r.operatorID, &r.reason, &r.banType,
			&r.startAt, &r.expireAt, &r.before); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var restored []string
	for _, r := range list {
		if _, err := tx.Exec(ctx, `UPDATE im_user_ban_record
			SET status = $2, updated_at = $3 WHERE id = $1`, r.id, model.BanStatusExpired, now); err != nil {
			return nil, fmt.Errorf("account store: mark ban expired: %w", err)
		}
		// 只有当前仍处于该到期临时封禁时才恢复账号，避免与管理员恢复/新封禁并发覆盖。
		tag, err := tx.Exec(ctx, `
			UPDATE im_user
			   SET account_status = $2, account_disabled_at = NULL, account_disabled_until = NULL,
			       account_disabled_reason = '', account_disabled_by = '', update_time = now()
			 WHERE user_id = $1 AND account_status = $3
			   AND account_disabled_until IS NOT NULL AND account_disabled_until <= $4`,
			r.userID, model.AccountStatusNormal, model.AccountStatusDisabled, now)
		if err != nil {
			return nil, fmt.Errorf("account store: restore expired user: %w", err)
		}
		changed := tag.RowsAffected() > 0
		if !changed {
			// 用户已被新封禁覆盖或被管理员手动处理，不写「自动恢复」审计，避免伪造恢复记录。
			continue
		}
		restored = append(restored, r.userID)
		audit := &model.UserBanRecord{
			ID:              newAccountRecordID(),
			OperationID:     newAccountRecordID(),
			UserID:          r.userID,
			TargetUserID:    r.userID,
			OperatorAdminID: "system",
			OperationType:   model.BanOperationAutoExpire,
			Reason:          "temporary ban expired",
			BanType:         r.banType,
			StartAt:         r.startAt,
			ExpireAt:        r.expireAt,
			Status:          model.BanStatusExpired,
			BeforeStatus:    model.AccountStatusDisabled,
			AfterStatus:     model.AccountStatusNormal,
			OperationTime:   now,
			OperationResult: model.BanResultSuccess,
			Source:          "scheduler",
		}
		if _, err := tx.Exec(ctx, `INSERT INTO im_user_ban_record(
			id, operation_id, request_id, user_id, target_user_id, operator_admin_id, operation_type,
			reason, ban_type, start_at, expire_at, status, before_status, after_status, operation_time,
			operation_result, failure_reason, source, created_at, updated_at)
			VALUES($1,$2,'',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,'',$16,now(),now())`,
			audit.ID, audit.OperationID, audit.UserID, audit.TargetUserID, audit.OperatorAdminID,
			audit.OperationType, audit.Reason, audit.BanType, audit.StartAt, audit.ExpireAt,
			audit.Status, audit.BeforeStatus, audit.AfterStatus, audit.OperationTime,
			audit.OperationResult, audit.Source); err != nil {
			return nil, fmt.Errorf("account store: insert auto expire record: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("account store: commit expire: %w", err)
	}
	return restored, nil
}
