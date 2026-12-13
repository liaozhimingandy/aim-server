package pg

import (
	"context"

	"github.com/aim-im/aim-tools/db/tx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// dbtx 抽象连接池与事务，DAO 从 context 中取当前执行器。
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

type txCtxKey struct{}

// conn 优先返回 context 中携带的事务，否则使用连接池。
func (d *DB) conn(ctx context.Context) dbtx {
	if t, ok := ctx.Value(txCtxKey{}).(pgx.Tx); ok {
		return t
	}
	return d.Pool
}

// begin 在事务上下文中开子事务，否则从连接池开启事务。
func (d *DB) begin(ctx context.Context) (pgx.Tx, error) {
	if t, ok := ctx.Value(txCtxKey{}).(pgx.Tx); ok {
		return t.Begin(ctx)
	}
	return d.Pool.Begin(ctx)
}

// Tx 是 aim-tools/db/tx.Tx 的 PostgreSQL 实现。
type Tx struct {
	db *DB
}

// NewTx 返回事务执行器。
func (d *DB) NewTx() tx.Tx {
	return &Tx{db: d}
}

func (t *Tx) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txCtxKey{}).(pgx.Tx); ok {
		return fn(ctx)
	}
	pgtx, err := t.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(context.WithValue(ctx, txCtxKey{}, pgtx)); err != nil {
		_ = pgtx.Rollback(ctx)
		return err
	}
	return pgtx.Commit(ctx)
}
