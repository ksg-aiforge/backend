package cockroach

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"log/slog"

	"github.com/cockroachdb/cockroach-go/v2/crdb"
	"github.com/jmoiron/sqlx"
)

//go:embed migrations/*.sql
var EmbedFS embed.FS

type Storage struct {
	logger *slog.Logger
	db     *sqlx.DB
}

func New(logger *slog.Logger, db *sqlx.DB) *Storage {
	return &Storage{logger: logger, db: db}
}

type txKey struct{}

type sqlxTxAdapter struct{ tx *sqlx.Tx }

func (a sqlxTxAdapter) Exec(ctx context.Context, statement string, args ...any) error {
	_, err := a.tx.ExecContext(ctx, statement, args...)
	return err
}

func (a sqlxTxAdapter) Commit(context.Context) error   { return a.tx.Commit() }
func (a sqlxTxAdapter) Rollback(context.Context) error { return a.tx.Rollback() }

func (s *Storage) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	return s.runInTx(ctx, nil, fn)
}

func (s *Storage) RunInReadTx(ctx context.Context, fn func(context.Context) error) error {
	return s.runInTx(ctx, &sql.TxOptions{ReadOnly: true}, fn)
}

func (s *Storage) runInTx(ctx context.Context, options *sql.TxOptions, fn func(context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(*sqlx.Tx); ok {
		return fn(ctx)
	}

	tx, err := s.db.BeginTxx(ctx, options)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	txCtx := context.WithValue(ctx, txKey{}, tx)
	attempts := 0
	err = crdb.ExecuteInTx(ctx, sqlxTxAdapter{tx: tx}, func() error {
		attempts++
		return fn(txCtx)
	})
	if attempts > 1 {
		s.logger.WarnContext(ctx, "retried CockroachDB transaction", slog.Int("attempts", attempts))
	}
	if err != nil {
		return fmt.Errorf("running transaction: %w", err)
	}

	return nil
}

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	GetContext(context.Context, any, string, ...any) error
	SelectContext(context.Context, any, string, ...any) error
}

func (s *Storage) connection(ctx context.Context) executor {
	if tx, ok := ctx.Value(txKey{}).(*sqlx.Tx); ok {
		return tx
	}

	return s.db
}
