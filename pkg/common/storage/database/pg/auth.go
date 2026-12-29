package pg

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

// 本文件是 Logto 统一认证相关的 PostgreSQL 访问层：
// 账户映射（users.account_id）、设备、会话、Refresh Token 哈希、扫码登录状态机。
// 与既有 database.User 接口分离，避免改动已经稳定的用户仓储契约；
// 认证链路只走本文件，不去改写 IM 协议层。

var (
	// ErrNotFound 表示记录不存在（各仓储统一语义）。
	ErrNotFound = model.ErrNotFound
	// ErrRefreshTokenReused 表示 Refresh Token 已被使用过（重放）。
	ErrRefreshTokenReused = model.ErrRefreshTokenReused
	// ErrStateConflict 表示状态机流转前置条件不满足。
	ErrStateConflict = model.ErrStateConflict
)

// AuthStore 汇总认证域的读写。
type AuthStore struct {
	db *DB
}

func NewAuthStore(db *DB) *AuthStore { return &AuthStore{db: db} }

// ---------------------------------------------------------------- account ---

// FindUserIDByAccountID 返回 account_id 对应的 AIM user_id。
func (s *AuthStore) FindUserIDByAccountID(ctx context.Context, accountID string) (string, error) {
	var userID string
	err := s.db.conn(ctx).QueryRow(ctx, `select user_id from im_user where account_id = $1`, accountID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return userID, errs.Wrap(err)
}

// BindAccountID 把 account_id 绑定到已存在的 AIM 用户（历史用户首次登录时使用）。
func (s *AuthStore) BindAccountID(ctx context.Context, userID, accountID string) error {
	tag, err := s.db.conn(ctx).Exec(ctx,
		`update im_user set account_id = $2, update_time = now()
          where user_id = $1 and (account_id is null or account_id = $2)`, userID, accountID)
	if err != nil {
		return errs.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		// 要么用户不存在，要么该账号已被别的 user 绑定。
		var exists bool
		if err := s.db.conn(ctx).QueryRow(ctx,
			`select exists(select 1 from im_user where user_id = $1)`, userID).Scan(&exists); err != nil {
			return errs.Wrap(err)
		}
		if !exists {
			return ErrNotFound
		}
		return ErrStateConflict
	}
	return nil
}

// CreateUserWithAccount 创建 AIM 用户并写入 account_id（同一事务，避免出现无归属的半成品）。
//
// aim_id 由数据库分配（AIM ID Standard 1.0 §aim_id，D2 决策）：对外公开的数字身份，
// 由序列 seq_aim_id 原子分配 + 唯一约束兜底，不含时间、账户中心 ID 或任何个人信息。
// 这里不再显式写 aim_id，交给列默认值 nextval('seq_aim_id')，保证任何插入路径都不会漏分配。
func (s *AuthStore) CreateUserWithAccount(ctx context.Context, userID, nickname, faceURL, accountID string) error {
	tx, err := s.db.begin(ctx)
	if err != nil {
		return errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`insert into im_user(user_id, nickname, face_url, account_id, create_time, update_time)
		 values($1,$2,$3,$4,now(),now())
		 on conflict (user_id) do nothing`, userID, nickname, faceURL, accountID); err != nil {
		return errs.Wrap(err)
	}
	if _, err := tx.Exec(ctx, `update im_user set account_id = $2, update_time = now() where user_id = $1 and account_id is null`,
		userID, accountID); err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(tx.Commit(ctx))
}

// UpdateUserProfile 在账户中心改了昵称/头像时同步到 AIM 用户档案（空值不覆盖）。
func (s *AuthStore) UpdateUserProfile(ctx context.Context, userID, nickname, faceURL string) error {
	if nickname == "" && faceURL == "" {
		return nil
	}
	_, err := s.db.conn(ctx).Exec(ctx,
		`update im_user set nickname = coalesce(nullif($2,''), nickname),
		                   face_url = coalesce(nullif($3,''), face_url),
		                   update_time = now()
		  where user_id = $1`, userID, nickname, faceURL)
	return errs.Wrap(err)
}

// TakeUser 读取 AIM 用户基础信息（昵称、头像）。
func (s *AuthStore) TakeUser(ctx context.Context, userID string) (nickname, faceURL string, err error) {
	err = s.db.conn(ctx).QueryRow(ctx, `select nickname, face_url from im_user where user_id = $1`, userID).
		Scan(&nickname, &faceURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return nickname, faceURL, errs.Wrap(err)
}

// TakeUserSettings 从 im_user.ex 的 settings 命名空间读取多端同步配置；未配置时返回空文档。
func (s *AuthStore) TakeUserSettings(ctx context.Context, userID string) (*model.UserSettings, error) {
	var raw string
	err := s.db.conn(ctx).QueryRow(ctx, `select coalesce(ex, '') from im_user where user_id = $1`, userID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return extractUserSettings(raw), nil
}

// SaveUserSettings 把多端同步配置合并写回 im_user.ex（同一事务加行锁），保留 ex 中其它字段。
func (s *AuthStore) SaveUserSettings(ctx context.Context, userID string, values map[string]any, updatedAt int64) (*model.UserSettings, error) {
	if values == nil {
		values = map[string]any{}
	}
	doc := &model.UserSettings{Version: 1, UpdatedAt: updatedAt, Values: values}
	tx, err := s.db.begin(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var raw string
	err = tx.QueryRow(ctx, `select coalesce(ex, '') from im_user where user_id = $1 for update`, userID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	root := make(map[string]json.RawMessage)
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" {
		if uerr := json.Unmarshal([]byte(trimmed), &root); uerr != nil || root == nil {
			// 兼容历史纯文本 ex：不丢弃原值，包到 legacy 字段里。
			root = make(map[string]json.RawMessage)
			if legacy, merr := json.Marshal(trimmed); merr == nil {
				root["legacy"] = legacy
			}
		}
	}
	settingsRaw, err := json.Marshal(doc)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	root["settings"] = settingsRaw
	nextEx, err := json.Marshal(root)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if _, err := tx.Exec(ctx, `update im_user set ex = $2, update_time = now() where user_id = $1`, userID, string(nextEx)); err != nil {
		return nil, errs.Wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, errs.Wrap(err)
	}
	return doc, nil
}

func extractUserSettings(raw string) *model.UserSettings {
	out := &model.UserSettings{Version: 1, Values: map[string]any{}}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return out
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return out
	}
	section, ok := root["settings"]
	if !ok {
		return out
	}
	var doc model.UserSettings
	if err := json.Unmarshal(section, &doc); err != nil {
		return out
	}
	if doc.Version <= 0 {
		doc.Version = 1
	}
	if doc.Values == nil {
		doc.Values = map[string]any{}
	}
	return &doc
}

// ---------------------------------------------------------------- devices ---

const deviceColumns = `id, user_id, device_id, device_type, device_name, platform, os_version, app_version,
       status, first_login_at, last_login_at, last_active_at, created_at, updated_at`

func scanDevice(row pgx.Row) (*model.Device, error) {
	d := &model.Device{}
	err := row.Scan(&d.ID, &d.UserID, &d.DeviceID, &d.DeviceType, &d.DeviceName, &d.Platform, &d.OSVersion,
		&d.AppVersion, &d.Status, &d.FirstLoginAt, &d.LastLoginAt, &d.LastActiveAt, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return d, nil
}

// UpsertDevice 复用同 device_id 的设备记录。设备允许切换账号：当已有记录属于其他用户时，
// 在同一事务内撤销旧用户在该设备上的活跃会话与 Refresh Token，并把设备归属转给新用户。
// 这样既支持同一设备换号登录，也保证同一时间只有一个账号在该设备上持有有效会话。
// select ... for update 保证并发换号下「单设备单账号」语义成立。
func (s *AuthStore) UpsertDevice(ctx context.Context, id string, d *model.Device) (*model.Device, *model.DeviceOwnershipChange, error) {
	tx, err := s.db.begin(ctx)
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := scanDevice(tx.QueryRow(ctx,
		`select `+deviceColumns+` from im_device where device_id = $1 for update`, d.DeviceID))
	switch {
	case errors.Is(err, ErrNotFound):
		created, err := scanDevice(tx.QueryRow(ctx,
			`insert into im_device(id, user_id, device_id, device_type, device_name, platform, os_version, app_version,
			                     status, first_login_at, last_login_at, last_active_at, created_at, updated_at)
			 values($1,$2,$3,$4,$5,$6,$7,$8,'active',now(),now(),now(),now(),now())
			 returning `+deviceColumns,
			id, d.UserID, d.DeviceID, d.DeviceType, d.DeviceName, d.Platform, d.OSVersion, d.AppVersion))
		if err != nil {
			return nil, nil, err
		}
		return created, nil, errs.Wrap(tx.Commit(ctx))
	case err != nil:
		return nil, nil, err
	}

	var change *model.DeviceOwnershipChange
	if existing.UserID != d.UserID {
		previous := *existing
		change = &model.DeviceOwnershipChange{PreviousDevice: &previous}

		rs, err := tx.Query(ctx,
			`update auth_session
			    set status = 'revoked', revoked_at = now(), revoke_reason = 'account_switched'
			  where device_id = $1 and user_id = $2 and status = 'active'
			 returning id`, d.DeviceID, existing.UserID)
		if err != nil {
			return nil, nil, errs.Wrap(err)
		}
		for rs.Next() {
			var sessionID string
			if err := rs.Scan(&sessionID); err != nil {
				rs.Close()
				return nil, nil, errs.Wrap(err)
			}
			change.RevokedSessionIDs = append(change.RevokedSessionIDs, sessionID)
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			return nil, nil, errs.Wrap(err)
		}

		if _, err := tx.Exec(ctx,
			`update auth_refresh_token
			    set revoked_at = now(), revoke_reason = 'account_switched'
			  where device_id = $1 and user_id = $2 and revoked_at is null`, d.DeviceID, existing.UserID); err != nil {
			return nil, nil, errs.Wrap(err)
		}
	}

	// 同设备重复登录复用记录并刷新描述信息；换号时同时转移归属并刷新首次登录时间。
	// 被撤销过的设备重新登录时恢复为 active。
	updated, err := scanDevice(tx.QueryRow(ctx,
		`update im_device
		    set user_id = $2, device_type = $3, device_name = $4, platform = $5, os_version = $6, app_version = $7,
		        status = 'active',
		        first_login_at = case when user_id <> $2 then now() else first_login_at end,
		        last_login_at = now(), last_active_at = now(), updated_at = now()
		  where device_id = $1
		 returning `+deviceColumns,
		d.DeviceID, d.UserID, d.DeviceType, d.DeviceName, d.Platform, d.OSVersion, d.AppVersion))
	if err != nil {
		return nil, nil, err
	}
	return updated, change, errs.Wrap(tx.Commit(ctx))
}

// TakeDevice 按 device_id 读设备。
func (s *AuthStore) TakeDevice(ctx context.Context, deviceID string) (*model.Device, error) {
	return scanDevice(s.db.conn(ctx).QueryRow(ctx, `select `+deviceColumns+` from im_device where device_id = $1`, deviceID))
}

// ListDevices 列出用户全部设备（含已撤销，便于客户端展示“已退出”状态）。
func (s *AuthStore) ListDevices(ctx context.Context, userID string) ([]*model.Device, error) {
	rs, err := s.db.conn(ctx).Query(ctx,
		`select `+deviceColumns+` from im_device where user_id = $1 order by last_login_at desc`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	var out []*model.Device
	for rs.Next() {
		d, err := scanDevice(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, errs.Wrap(rs.Err())
}

// RevokeDevice 撤销设备：置为 revoked 并返回被一并撤销的会话。
func (s *AuthStore) RevokeDevice(ctx context.Context, userID, deviceID, reason string, now time.Time) (*model.Device, []string, error) {
	tx, err := s.db.begin(ctx)
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	d, err := scanDevice(tx.QueryRow(ctx,
		`update im_device set status = 'revoked', updated_at = now()
		  where device_id = $1 and user_id = $2
		 returning `+deviceColumns, deviceID, userID))
	if err != nil {
		return nil, nil, err
	}

	rs, err := tx.Query(ctx,
		`update auth_session set status = 'revoked', revoked_at = $3, revoke_reason = $4
		  where device_id = $1 and user_id = $2 and status = 'active'
		 returning id`, deviceID, userID, now, reason)
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}
	var sessionIDs []string
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			rs.Close()
			return nil, nil, errs.Wrap(err)
		}
		sessionIDs = append(sessionIDs, id)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, nil, errs.Wrap(err)
	}

	if _, err := tx.Exec(ctx,
		`update auth_refresh_token set revoked_at = $2, revoke_reason = $3
		  where device_id = $1 and user_id = $4 and revoked_at is null`,
		deviceID, now, reason, userID); err != nil {
		return nil, nil, errs.Wrap(err)
	}
	return d, sessionIDs, errs.Wrap(tx.Commit(ctx))
}

// TouchDevice 更新最近活跃时间（节流可放在调用方）。
func (s *AuthStore) TouchDevice(ctx context.Context, deviceID string) error {
	_, err := s.db.conn(ctx).Exec(ctx, `update im_device set last_active_at = now() where device_id = $1`, deviceID)
	return errs.Wrap(err)
}

// --------------------------------------------------------------- sessions ---

const sessionColumns = `id, user_id, device_id, platform, status, created_at, last_refresh_at, expires_at,
       revoked_at, revoke_reason`

func scanSession(row pgx.Row) (*model.AuthSession, error) {
	v := &model.AuthSession{}
	err := row.Scan(&v.ID, &v.UserID, &v.DeviceID, &v.Platform, &v.Status, &v.CreatedAt, &v.LastRefreshAt,
		&v.ExpiresAt, &v.RevokedAt, &v.RevokeReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

func (s *AuthStore) CreateSession(ctx context.Context, v *model.AuthSession) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into auth_session(id, user_id, device_id, platform, status, created_at, expires_at)
		 values($1,$2,$3,$4,'active',now(),$5)`, v.ID, v.UserID, v.DeviceID, v.Platform, v.ExpiresAt)
	return errs.Wrap(err)
}

func (s *AuthStore) TakeSession(ctx context.Context, id string) (*model.AuthSession, error) {
	return scanSession(s.db.conn(ctx).QueryRow(ctx, `select `+sessionColumns+` from auth_session where id = $1`, id))
}

// MarkSessionRefreshed 刷新成功后更新会话活跃时间。
func (s *AuthStore) MarkSessionRefreshed(ctx context.Context, id string, expiresAt time.Time) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`update auth_session set last_refresh_at = now(), expires_at = $2
		  where id = $1 and status = 'active'`, id, expiresAt)
	return errs.Wrap(err)
}

// RevokeSessions 按会话 ID 批量撤销（logout / logout-all 使用）。
func (s *AuthStore) RevokeSessions(ctx context.Context, sessionIDs []string, reason string, now time.Time) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	tx, err := s.db.begin(ctx)
	if err != nil {
		return errs.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`update auth_session set status = 'revoked', revoked_at = $2, revoke_reason = $3
		  where id = any($1) and status = 'active'`, sessionIDs, now, reason); err != nil {
		return errs.Wrap(err)
	}
	if _, err := tx.Exec(ctx,
		`update auth_refresh_token set revoked_at = $2, revoke_reason = $3
		  where session_id = any($1) and revoked_at is null`, sessionIDs, now, reason); err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(tx.Commit(ctx))
}

// ActiveSessionIDsByDevice 返回设备下仍然有效的会话（logout-all 用）。
func (s *AuthStore) ActiveSessionIDsByDevice(ctx context.Context, userID, deviceID string) ([]string, error) {
	rs, err := s.db.conn(ctx).Query(ctx,
		`select id from auth_session where user_id = $1 and device_id = $2 and status = 'active'`, userID, deviceID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, id)
	}
	return out, errs.Wrap(rs.Err())
}

// ---------------------------------------------------------- refresh token ---

// CreateRefreshToken 落库一个 Refresh Token 哈希。
func (s *AuthStore) CreateRefreshToken(ctx context.Context, v *model.RefreshToken) error {
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into auth_refresh_token(id, session_id, user_id, device_id, token_hash, issued_at, expires_at)
		 values($1,$2,$3,$4,$5,now(),$6)`, v.ID, v.SessionID, v.UserID, v.DeviceID, v.TokenHash, v.ExpiresAt)
	return errs.Wrap(err)
}

// ConsumeRefreshToken 原子地把 Refresh Token 标记为已用，并把 rotated_to 指向新 token。
// 返回 row 的任何失败都意味着「不存在 / 已用过 / 已撤销 / 已过期」，由调用方做安全处理。
func (s *AuthStore) ConsumeRefreshToken(ctx context.Context, tokenHash, rotatedTo string) (*model.RefreshToken, error) {
	row := s.db.conn(ctx).QueryRow(ctx,
		`update auth_refresh_token
		    set used_at = now(), rotated_to = $2
		  where token_hash = $1 and used_at is null and revoked_at is null and expires_at > now()
		 returning id, session_id, user_id, device_id, token_hash, issued_at, expires_at, used_at, rotated_to,
		           revoked_at, revoke_reason`, tokenHash, rotatedTo)
	v := &model.RefreshToken{}
	err := row.Scan(&v.ID, &v.SessionID, &v.UserID, &v.DeviceID, &v.TokenHash, &v.IssuedAt, &v.ExpiresAt,
		&v.UsedAt, &v.RotatedTo, &v.RevokedAt, &v.RevokeReason)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.Wrap(err)
	}
	// 区分「已用过（重放）」与其他失效，便于上层触发安全处理。
	var used bool
	if err := s.db.conn(ctx).QueryRow(ctx,
		`select used_at is not null from auth_refresh_token where token_hash = $1`, tokenHash).Scan(&used); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, errs.Wrap(err)
	}
	if used {
		return nil, ErrRefreshTokenReused
	}
	return nil, ErrNotFound
}

// FindRefreshToken 读取任意状态的 Refresh Token 记录（用于重放宽限等审计判断）。
func (s *AuthStore) FindRefreshToken(ctx context.Context, tokenHash string) (*model.RefreshToken, error) {
	row := s.db.conn(ctx).QueryRow(ctx,
		`select id, session_id, user_id, device_id, token_hash, issued_at, expires_at, used_at, rotated_to,
		        revoked_at, revoke_reason
		   from auth_refresh_token where token_hash = $1`, tokenHash)
	v := &model.RefreshToken{}
	if err := row.Scan(&v.ID, &v.SessionID, &v.UserID, &v.DeviceID, &v.TokenHash, &v.IssuedAt, &v.ExpiresAt,
		&v.UsedAt, &v.RotatedTo, &v.RevokedAt, &v.RevokeReason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, errs.Wrap(err)
	}
	return v, nil
}

// --------------------------------------------------------------- qr login ---

const qrColumns = `qr_login_id, ticket, status, user_id, poll_secret_hash, device_id, device_type, device_name,
       platform, os_version, app_version, ip, client_ua, session_id, created_at, expires_at, scanned_at,
       confirmed_at, completed_at, rejected_at, cancelled_at, claimed_at`

func scanQR(row pgx.Row) (*model.QRLogin, error) {
	v := &model.QRLogin{}
	err := row.Scan(&v.QRLoginID, &v.Ticket, &v.Status, &v.UserID, &v.PollSecretHash, &v.DeviceID, &v.DeviceType,
		&v.DeviceName, &v.Platform, &v.OSVersion, &v.AppVersion, &v.IP, &v.ClientUA, &v.SessionID, &v.CreatedAt,
		&v.ExpiresAt, &v.ScannedAt, &v.ConfirmedAt, &v.CompletedAt, &v.RejectedAt, &v.CancelledAt, &v.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return v, nil
}

func (s *AuthStore) CreateQRLogin(ctx context.Context, v *model.QRLogin) error {
	// device_id 必须一起写入：确认登录时要按它复用/创建 Device，
	// 漏掉会让每台新设备都落成 device_id 为空的行，无法复用也无法按设备撤销。
	_, err := s.db.conn(ctx).Exec(ctx,
		`insert into auth_qr_login(qr_login_id, ticket, status, poll_secret_hash, device_id, device_type, device_name,
		                            platform, os_version, app_version, ip, client_ua, expires_at)
		 values($1,$2,'WAITING',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		v.QRLoginID, v.Ticket, v.PollSecretHash, v.DeviceID, v.DeviceType, v.DeviceName, v.Platform, v.OSVersion,
		v.AppVersion, v.IP, v.ClientUA, v.ExpiresAt)
	return errs.Wrap(err)
}

func (s *AuthStore) TakeQRLogin(ctx context.Context, qrLoginID string) (*model.QRLogin, error) {
	return scanQR(s.db.conn(ctx).QueryRow(ctx, `select `+qrColumns+` from auth_qr_login where qr_login_id = $1`, qrLoginID))
}

// TakeQRLoginByTicket 按二维码里携带的 ticket 查记录（移动端扫码后使用）。
func (s *AuthStore) TakeQRLoginByTicket(ctx context.Context, ticket string) (*model.QRLogin, error) {
	return scanQR(s.db.conn(ctx).QueryRow(ctx, `select `+qrColumns+` from auth_qr_login where ticket = $1`, ticket))
}

// SessionIDByTokenHash 用 Refresh Token 哈希反查会话（重放检测后撤销整个会话）。
func (s *AuthStore) SessionIDByTokenHash(ctx context.Context, hash string) (string, error) {
	var sid string
	err := s.db.conn(ctx).QueryRow(ctx,
		`select session_id from auth_refresh_token where token_hash = $1`, hash).Scan(&sid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return sid, errs.Wrap(err)
}

// ActiveSessionIDsByUser 返回用户全部有效会话（logout-all 使用）。
func (s *AuthStore) ActiveSessionIDsByUser(ctx context.Context, userID string) ([]string, error) {
	rs, err := s.db.conn(ctx).Query(ctx,
		`select id from auth_session where user_id = $1 and status = 'active'`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, id)
	}
	return out, errs.Wrap(rs.Err())
}

// MarkQRExpired 把过期但还停在 WAITING/SCANNED 的记录落到 EXPIRED。
func (s *AuthStore) MarkQRExpired(ctx context.Context) (int64, error) {
	tag, err := s.db.conn(ctx).Exec(ctx,
		`update auth_qr_login set status = 'EXPIRED'
		  where status in ('WAITING','SCANNED') and expires_at <= now()`)
	if err != nil {
		return 0, errs.Wrap(err)
	}
	return tag.RowsAffected(), nil
}

// MarkQRScanned 移动端扫码：WAITING → SCANNED（不自动登录）。
func (s *AuthStore) MarkQRScanned(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error) {
	v, err := scanQR(s.db.conn(ctx).QueryRow(ctx,
		`update auth_qr_login set status = 'SCANNED', user_id = $2, scanned_at = now()
		  where qr_login_id = $1 and status = 'WAITING' and expires_at > now()
		 returning `+qrColumns, qrLoginID, userID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStateConflict
	}
	return v, err
}

// MarkQRConfirmed 移动端确认：SCANNED → CONFIRMED，且扫码人必须与确认人一致。
func (s *AuthStore) MarkQRConfirmed(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error) {
	v, err := scanQR(s.db.conn(ctx).QueryRow(ctx,
		`update auth_qr_login set status = 'CONFIRMED', confirmed_at = now()
		  where qr_login_id = $1 and user_id = $2 and status = 'SCANNED' and expires_at > now()
		 returning `+qrColumns, qrLoginID, userID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStateConflict
	}
	return v, err
}

// MarkQRRejected / MarkQRCancelled：终态，不允许再被 poll 领取。
func (s *AuthStore) MarkQRRejected(ctx context.Context, qrLoginID, userID string) (*model.QRLogin, error) {
	v, err := scanQR(s.db.conn(ctx).QueryRow(ctx,
		`update auth_qr_login set status = 'REJECTED', rejected_at = now()
		  where qr_login_id = $1 and user_id = $2 and status = 'SCANNED'
		 returning `+qrColumns, qrLoginID, userID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStateConflict
	}
	return v, err
}

func (s *AuthStore) MarkQRCancelled(ctx context.Context, qrLoginID string) (*model.QRLogin, error) {
	v, err := scanQR(s.db.conn(ctx).QueryRow(ctx,
		`update auth_qr_login set status = 'CANCELLED', cancelled_at = now()
		  where qr_login_id = $1 and status in ('WAITING','SCANNED')
		 returning `+qrColumns, qrLoginID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStateConflict
	}
	return v, err
}

// ClaimQRLogin 把 CONFIRMED 一次性推进到 COMPLETED 并写入会话，保证 Token 只能领取一次。
func (s *AuthStore) ClaimQRLogin(ctx context.Context, qrLoginID, sessionID string) (*model.QRLogin, error) {
	v, err := scanQR(s.db.conn(ctx).QueryRow(ctx,
		`update auth_qr_login set status = 'COMPLETED', completed_at = now(), claimed_at = now(), session_id = $2
		  where qr_login_id = $1 and status = 'CONFIRMED' and claimed_at is null
		 returning `+qrColumns, qrLoginID, sessionID))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrStateConflict
	}
	return v, err
}
