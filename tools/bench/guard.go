package bench

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// BenchDatabaseName is the only PostgreSQL database that benchmark commands are allowed to touch.
const BenchDatabaseName = "ones_bench"

// ErrWrongDatabase indicates that a benchmark command was pointed at a database other than ones_bench.
var ErrWrongDatabase = errors.New("benchmark commands only accept the ones_bench database")

// ValidateDSN parses a PostgreSQL connection string and rejects any target database other than ones_bench.
func ValidateDSN(dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return fmt.Errorf("%w: empty connection string", ErrWrongDatabase)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse benchmark database URL: %w", err)
	}
	if cfg.Database != BenchDatabaseName {
		return fmt.Errorf("%w: got database %q", ErrWrongDatabase, cfg.Database)
	}
	return nil
}

// VerifyDatabase confirms via PostgreSQL that the live connection is attached to ones_bench.
func VerifyDatabase(ctx context.Context, db *sql.DB) error {
	var current string
	if err := db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&current); err != nil {
		return fmt.Errorf("check current database: %w", err)
	}
	if current != BenchDatabaseName {
		return fmt.Errorf("%w: connected to %q", ErrWrongDatabase, current)
	}
	return nil
}
