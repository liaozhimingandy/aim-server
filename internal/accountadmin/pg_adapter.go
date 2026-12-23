package accountadmin

import (
	"context"
	"time"

	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/model"
)

// PGStore 把 pg.AccountStore 适配为 accountadmin.Store。
type PGStore struct {
	db *pg.AccountStore
}

func NewPGStore(db *pg.DB) *PGStore {
	return &PGStore{db: pg.NewAccountStore(db)}
}

func (s *PGStore) GetAccountStatus(ctx context.Context, userID string) (*model.UserAccount, error) {
	return s.db.GetAccountStatus(ctx, userID)
}

func (s *PGStore) DisableUser(ctx context.Context, p DisableParams) (*model.UserBanRecord, bool, error) {
	res, err := s.db.DisableUser(ctx, pg.DisableUserParams{
		UserID: p.UserID, OperatorAdminID: p.OperatorAdminID, Reason: p.Reason,
		BanType: p.BanType, ExpireAt: p.ExpireAt, RequestID: p.RequestID,
		Source: p.Source, Now: p.Now,
	})
	if err != nil {
		return nil, false, err
	}
	return res.Record, res.Changed, nil
}

func (s *PGStore) EnableUser(ctx context.Context, userID, operatorID, reason, requestID string, now time.Time) (*model.UserBanRecord, bool, error) {
	res, err := s.db.EnableUser(ctx, userID, operatorID, reason, requestID, now)
	if err != nil {
		return nil, false, err
	}
	return res.Record, res.Changed, nil
}

func (s *PGStore) CreateAdminOperation(ctx context.Context, operationType, userID, operatorID, reason, requestID, source string, now time.Time) (*model.UserBanRecord, bool, error) {
	res, err := s.db.CreateAdminOperation(ctx, operationType, userID, operatorID, reason, requestID, source, now)
	if err != nil {
		return nil, false, err
	}
	return res.Record, res.Changed, nil
}

func (s *PGStore) UpdateOperationResult(ctx context.Context, operationID, result, failureReason string, now time.Time) error {
	return s.db.UpdateOperationResult(ctx, operationID, result, failureReason, now)
}

func (s *PGStore) ListBanRecords(ctx context.Context, f model.BanRecordFilter) (*model.BanRecordPage, error) {
	return s.db.ListBanRecords(ctx, f)
}

func (s *PGStore) RevokeAllUserSessions(ctx context.Context, userID, reason string, now time.Time) ([]string, error) {
	return s.db.RevokeAllUserSessions(ctx, userID, reason, now)
}

func (s *PGStore) ListUserSessions(ctx context.Context, userID string, page, pageSize int) (int64, []*model.UserSessionView, error) {
	return s.db.ListUserSessions(ctx, userID, page, pageSize)
}

func (s *PGStore) ExpireUserBans(ctx context.Context, limit int, now time.Time) ([]string, error) {
	return s.db.ExpireUserBans(ctx, limit, now)
}
