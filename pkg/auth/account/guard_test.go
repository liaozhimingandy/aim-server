package account

import (
	"context"
	"errors"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

type fakeStatusReader struct {
	acc *model.UserAccount
	err error
}

func (f *fakeStatusReader) GetAccountStatus(context.Context, string) (*model.UserAccount, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.acc, nil
}

func TestGuard_Check(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	past := now.Add(-time.Minute)
	tests := []struct {
		name      string
		acc       *model.UserAccount
		err       error
		wantErr   bool
		wantGuard bool
		iface     bool
	}{
		{name: "normal allowed", acc: &model.UserAccount{Status: model.AccountStatusNormal}},
		{name: "permanent disabled rejected", acc: &model.UserAccount{Status: model.AccountStatusDisabled}, wantErr: true, iface: true},
		{name: "temporary future rejected", acc: &model.UserAccount{Status: model.AccountStatusDisabled, DisabledUntil: &future}, wantErr: true, iface: true},
		{name: "temporary expired allowed", acc: &model.UserAccount{Status: model.AccountStatusDisabled, DisabledUntil: &past}},
		{name: "deleted rejected", acc: &model.UserAccount{Status: model.AccountStatusDeleted}, wantErr: true, iface: true},
		{name: "unknown state fails closed", acc: &model.UserAccount{Status: 99}, wantErr: true, wantGuard: true},
		{name: "not found fails closed", err: model.ErrAccountNotFound, wantErr: true, iface: true},
		{name: "db outage fails closed", err: errors.New("db down"), wantErr: true, wantGuard: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGuard(&fakeStatusReader{acc: tc.acc, err: tc.err}, nil)
			g.SetClock(func() time.Time { return now })
			err := g.Check(context.Background(), "u1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("Check err=%v wantErr=%v", err, tc.wantErr)
			}
			if tc.iface {
				if _, ok := IsDisabled(err); !ok {
					t.Fatalf("expected DisabledError, got %v", err)
				}
			}
			if tc.wantGuard && !errors.Is(err, ErrGuardUnavailable) {
				t.Fatalf("expected ErrGuardUnavailable, got %v", err)
			}
		})
	}
}

func TestGuard_NilOrEmptyUserFailsClosed(t *testing.T) {
	var g *Guard
	if err := g.Check(context.Background(), "u1"); !errors.Is(err, ErrGuardUnavailable) {
		t.Fatalf("nil guard must fail closed, got %v", err)
	}
	g2 := NewGuard(&fakeStatusReader{}, nil)
	if err := g2.Check(context.Background(), ""); !errors.Is(err, ErrGuardUnavailable) {
		t.Fatalf("empty user must fail closed, got %v", err)
	}
}

func TestEffectiveStatus(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Second)
	if got := (&model.UserAccount{Status: model.AccountStatusDisabled, DisabledUntil: &past}).EffectiveStatus(now); got != model.AccountStatusNormal {
		t.Fatalf("expired temp ban effective=%v want normal", got)
	}
	if got := (&model.UserAccount{Status: model.AccountStatusDisabled}).EffectiveStatus(now); got != model.AccountStatusDisabled {
		t.Fatalf("permanent ban effective=%v want disabled", got)
	}
}
