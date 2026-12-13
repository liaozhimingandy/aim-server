// Package pg 提供 AIM Server 的 PostgreSQL 19 存储访问层。
// 它负责连接池、版本化 Schema Migration 与各业务 DAO 的 PostgreSQL 实现。
package pg

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/aim-im/aim-server/v3/pkg/common/config"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB 是 PostgreSQL 连接池包装。
type DB struct {
	Pool *pgxpool.Pool
}

// Open 依据配置创建连接池，连接池上限、空闲连接数、连接存活/空闲时长均来自配置。
func Open(ctx context.Context, cfg config.Postgres) (*DB, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DSN())
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}
	if cfg.MaxOpenConns > 0 {
		poolCfg.MaxConns = int32(cfg.MaxOpenConns)
	}
	// pgx 的 MinConns 表示保底空闲连接，对应配置里的 maxIdleConns。
	if cfg.MaxIdleConns > 0 {
		poolCfg.MinConns = int32(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifeTime > 0 {
		poolCfg.MaxConnLifetime = time.Duration(cfg.ConnMaxLifeTime) * time.Minute
	}
	if cfg.ConnMaxIdleTime > 0 {
		poolCfg.MaxConnIdleTime = time.Duration(cfg.ConnMaxIdleTime) * time.Minute
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: new pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	return &DB{Pool: pool}, nil
}

// Close 关闭连接池。
func (d *DB) Close() {
	if d != nil && d.Pool != nil {
		d.Pool.Close()
	}
}

// ServerVersion 返回数据库版本，用于启动自检（必须为 19.x）。
func (d *DB) ServerVersion(ctx context.Context) (string, error) {
	var v string
	if err := d.Pool.QueryRow(ctx, "select current_setting('server_version')").Scan(&v); err != nil {
		return "", err
	}
	return v, nil
}

const migrationsTableDDL = `
create table if not exists schema_migrations (
  version     text primary key,
  checksum    text not null,
  applied_at  timestamptz not null default now(),
  duration_ms bigint not null default 0
);`

// migrateLockKey 是 Migrate 使用的 PostgreSQL 咨询锁键，避免多实例并发迁移。
const migrateLockKey int64 = 0x41494D5F4D4947 // "AIM_MIG"

// Migrate 按版本顺序执行 migrations/*.sql。
// 相同版本重复执行会被跳过；同版本但内容变化时拒绝执行，避免隐式改表。
func (d *DB) Migrate(ctx context.Context) error {
	// 用会话级咨询锁串行化多实例启动时的迁移，锁随连接释放自动解除。
	conn, err := d.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("postgres: acquire migrate lock conn: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "select pg_advisory_lock($1)", migrateLockKey); err != nil {
		return fmt.Errorf("postgres: acquire migrate lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(ctx, "select pg_advisory_unlock($1)", migrateLockKey)
	}()

	if _, err := conn.Exec(ctx, migrationsTableDDL); err != nil {
		return fmt.Errorf("postgres: create schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(body))
		var existing string
		err = conn.QueryRow(ctx, "select checksum from schema_migrations where version=$1", name).Scan(&existing)
		switch {
		case err == nil && existing == sum:
			continue
		case err == nil && existing != sum:
			return fmt.Errorf("postgres: migration %s checksum changed (applied=%s current=%s)", name, existing, sum)
		}
		start := time.Now()
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("postgres: apply migration %s: %w", name, err)
		}
		ms := time.Since(start).Milliseconds()
		if _, err := tx.Exec(ctx,
			"insert into schema_migrations(version,checksum,duration_ms) values($1,$2,$3) on conflict (version) do update set checksum=excluded.checksum, applied_at=now(), duration_ms=excluded.duration_ms",
			name, sum, ms); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}
