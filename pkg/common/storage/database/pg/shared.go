package pg

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/aim-im/aim-server/v3/pkg/common/config"
)

var (
	sharedMu sync.Mutex
	shared   *DB
)

// OpenShared 返回进程内共享的 PostgreSQL 连接池，并在首次打开时执行 Schema Migration。
// 多个服务实例共用同一进程内的池，避免重复建连。
func OpenShared(ctx context.Context, cfg config.Postgres) (*DB, error) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared != nil {
		return shared, nil
	}
	if !cfg.Enable {
		return nil, fmt.Errorf("postgres: storage disabled, enable=true is required")
	}
	db, err := Open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	ver, err := db.ServerVersion(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	if !strings.HasPrefix(ver, "19.") {
		db.Close()
		return nil, fmt.Errorf("postgres: require 19.x, got %s", ver)
	}
	if cfg.MigrateOnStart {
		if err := db.Migrate(ctx); err != nil {
			db.Close()
			return nil, err
		}
	}
	shared = db
	return shared, nil
}
