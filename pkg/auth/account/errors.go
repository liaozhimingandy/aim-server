// Package account 提供账号禁用的统一安全判定与错误类型。
// 登录、Refresh、扫码、旧 Token 鉴权和业务 API 鉴权都必须经过同一个 Guard，
// 避免不同入口各自判断账号状态导致语义不一致。
package account

import (
	"errors"
	"time"

	"aim/aim-server/pkg/common/storage/model"
)

// ErrGuardUnavailable 表示账号状态无法确认，调用方必须 fail closed。
var ErrGuardUnavailable = errors.New("account: status check unavailable")

// DisabledError 表示账号处于禁用/删除状态，或临时封禁尚未到期。
type DisabledError struct {
	UserID string
	Status int16
	Until  *time.Time
}

func (e *DisabledError) Error() string {
	if e.Status == model.AccountStatusDeleted {
		return "account: account has been deleted"
	}
	return "account: account has been disabled"
}

// IsDisabled 判断错误是否为账号禁用类错误。
func IsDisabled(err error) (*DisabledError, bool) {
	var target *DisabledError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}
