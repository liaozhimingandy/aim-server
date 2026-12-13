package database

import (
	"errors"
)

// UpdateResult 描述一次写操作的匹配/影响行数。
// 用它替代驱动层的 UpdateResult，避免业务层依赖具体数据库驱动类型。
type UpdateResult struct {
	MatchedCount  int64
	ModifiedCount int64
}

// ErrDuplicateKey 表示唯一约束冲突（例如重复 server_msg_id 或 (conversation_id, seq) 冲突）。
var ErrDuplicateKey = errors.New("duplicate key")

// ErrRecordNotFound 表示记录不存在。
var ErrRecordNotFound = errors.New("record not found")

// IsDuplicateKeyError 判断错误是否为唯一约束冲突。
func IsDuplicateKeyError(err error) bool {
	return errors.Is(err, ErrDuplicateKey)
}

// IsNotFoundError 判断错误是否为记录不存在。
func IsNotFoundError(err error) bool {
	return errors.Is(err, ErrRecordNotFound)
}
