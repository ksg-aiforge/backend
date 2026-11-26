package cockroach

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/cockroachdb"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
)

func New(ctx context.Context, config *Config, log *slog.Logger) (*sqlx.DB, error) {
	if config == nil {
		return nil, errors.New("cockroach config is required")
	}
	parsed, err := config.connectionConfig()
	if err != nil {
		return nil, err
	}

	db := sqlx.NewDb(stdlib.OpenDB(*parsed), "pgx")
	db.SetMaxOpenConns(positiveOr(config.MaxOpenConns, 50))
	db.SetMaxIdleConns(positiveOr(config.MaxIdleConns, 50))
	db.SetConnMaxLifetime(positiveOr(config.ConnMaxLifetime, 30*time.Minute))
	db.SetConnMaxIdleTime(positiveOr(config.ConnMaxIdleTime, 5*time.Minute))

	connectCtx, cancel := context.WithTimeout(ctx, parsed.ConnectTimeout)
	defer cancel()

	if err = db.PingContext(connectCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connecting to CockroachDB: %w", err)
	}

	log.InfoContext(ctx, "connected to CockroachDB", slog.String("database", parsed.Database))

	return db, nil
}

// Migrate owns db after opening the migration driver.
func Migrate(files fs.FS, db *sql.DB, path, database string) error {
	source, err := iofs.New(files, path)
	if err != nil {
		return fmt.Errorf("opening migration source: %w", err)
	}

	driver, err := cockroachdb.WithInstance(db, &cockroachdb.Config{DatabaseName: database})
	if err != nil {
		_ = source.Close()
		return fmt.Errorf("opening CockroachDB migration driver: %w", err)
	}

	migrator, err := migrate.NewWithInstance(path, source, "cockroachdb", driver)
	if err != nil {
		_ = source.Close()
		return fmt.Errorf("creating CockroachDB migrator: %w", err)
	}

	migrator.LockTimeout = 30 * time.Second
	err = migrator.Up()
	sourceErr, databaseErr := migrator.Close()
	if errors.Is(err, migrate.ErrNoChange) {
		err = nil
	}
	if err = errors.Join(err, sourceErr, databaseErr); err != nil {
		return fmt.Errorf("applying CockroachDB migrations: %w", err)
	}

	return nil
}
