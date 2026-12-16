// Package pg 提供 AIM Server 的 PostgreSQL 19 存储访问层。
// 它负责连接池、版本化 Schema Migration 与各业务 DAO 的 PostgreSQL 实现。
package pg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"aim/aim-server/pkg/common/config"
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

// normalizeMigration 把迁移脚本规范化为 LF 换行并去掉 UTF-8 BOM。
// go:embed 读取的是构建时机工作区里的原始字节：Windows 本地构建拿到 CRLF，
// Linux CI 构建拿到 LF，同一份脚本会算出两个 checksum。规范化后再哈希，
// 换行风格就不再影响版本校验。
func normalizeMigration(body []byte) []byte {
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	if !bytes.ContainsRune(body, '\r') {
		return body
	}
	body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(body, []byte("\r"), []byte("\n"))
}

// migrationChecksum 返回写入 schema_migrations 的规范校验和。
func migrationChecksum(body []byte) string {
	sum := sha256.Sum256(normalizeMigration(body))
	return fmt.Sprintf("%x", sum)
}

// legacyMigrationChecksums 返回历史版本可能写入过的校验和。
// 早期实现直接对原始字节哈希，用 CRLF 构建出的镜像会把 CRLF 版本的哈希写库。
// 这类记录内容并未变化，识别后把记录刷新为规范校验和即可，不应阻断启动。
func legacyMigrationChecksums(body []byte) []string {
	normalized := normalizeMigration(body)
	crlf := bytes.ReplaceAll(normalized, []byte("\n"), []byte("\r\n"))
	candidates := [][]byte{normalized, crlf, body}
	sums := make([]string, 0, len(candidates))
	for _, c := range candidates {
		sum := sha256.Sum256(c)
		sums = append(sums, fmt.Sprintf("%x", sum))
	}
	return sums
}

// isLegacyChecksum 判断落库的 checksum 是否只是历史换行差异造成的。
func isLegacyChecksum(body []byte, existing string) bool {
	for _, s := range legacyMigrationChecksums(body) {
		if s == existing {
			return true
		}
	}
	return false
}

// migrateLockTimeout 是等待迁移咨询锁的上限。
// 拿不到锁说明有另一个实例正在迁移，或者有历史会话级锁泄漏在连接池里。
const migrateLockTimeout = 60 * time.Second

// Migrate 按版本顺序执行 migrations/*.sql。
// 相同版本重复执行会被跳过；同版本但内容变化时拒绝执行，避免隐式改表。
func (d *DB) Migrate(ctx context.Context) error {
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
		// 执行与校验都使用规范化后的脚本，避免换行风格影响入库结果。
		if err := d.applyMigration(ctx, name, normalizeMigration(body)); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration 在单个事务里完成「取锁 → 判断版本 → 执行脚本 → 记录版本」。
// 锁使用事务级咨询锁（pg_try_advisory_xact_lock）：
// 事务提交或回滚时自动释放，不会像会话级 pg_advisory_lock 那样，
// 在 pgbouncer 这类连接池复用后端连接时把锁遗留在池里，
// 导致后续所有实例卡在等锁上、服务永远不开始监听。
func (d *DB) applyMigration(ctx context.Context, name string, body []byte) error {
	sum := migrationChecksum(body)

	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	deadline := time.Now().Add(migrateLockTimeout)
	for {
		var locked bool
		if err := tx.QueryRow(ctx, "select pg_try_advisory_xact_lock($1)", migrateLockKey).Scan(&locked); err != nil {
			return fmt.Errorf("postgres: acquire migrate lock: %w", err)
		}
		if locked {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("postgres: wait migration lock timeout after %s: "+
				"another AIM instance is migrating, or a leaked session-level advisory lock "+
				"is held by a pooled connection; inspect pg_locks where locktype='advisory' "+
				"and terminate the holder with pg_terminate_backend(pid)", migrateLockTimeout)
		}
		time.Sleep(200 * time.Millisecond)
	}

	if _, err := tx.Exec(ctx, migrationsTableDDL); err != nil {
		return fmt.Errorf("postgres: create schema_migrations: %w", err)
	}

	var existing string
	err = tx.QueryRow(ctx, "select checksum from schema_migrations where version=$1", name).Scan(&existing)
	switch {
	case err == nil && existing == sum:
		return tx.Commit(ctx)
	case err == nil && isLegacyChecksum(body, existing):
		// 内容未变，只是历史记录用了非规范换行算出的哈希；刷新后提交。
		if _, err := tx.Exec(ctx,
			"update schema_migrations set checksum=$2 where version=$1", name, sum); err != nil {
			return fmt.Errorf("postgres: refresh legacy checksum of %s: %w", name, err)
		}
		return tx.Commit(ctx)
	case err == nil && existing != sum:
		return fmt.Errorf("postgres: migration %s checksum changed (applied=%s current=%s): "+
			"the script content differs from the applied version; "+
			"add a new migration instead of editing an applied one, "+
			"or recreate the test schema and restart", name, existing, sum)
	}

	start := time.Now()
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		return fmt.Errorf("postgres: apply migration %s: %w", name, err)
	}
	ms := time.Since(start).Milliseconds()
	if _, err := tx.Exec(ctx,
		"insert into schema_migrations(version,checksum,duration_ms) values($1,$2,$3) on conflict (version) do update set checksum=excluded.checksum, applied_at=now(), duration_ms=excluded.duration_ms",
		name, sum, ms); err != nil {
		return fmt.Errorf("postgres: record migration %s: %w", name, err)
	}
	return tx.Commit(ctx)
}
