// Package db provides database connection pool configuration, transaction and
// savepoint management, retryable transaction execution, PostgreSQL error
// classification, and helpers for scanning already-obtained SQL result sets.
//
// Domain and query packages execute statically inspectable SQL directly on
// *sql.Tx or *sql.DB. This package does not accept SQL strings from callers.
package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// PoolConfig configures *sql.DB connection pooling parameters.
type PoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// ApplyPoolConfig applies pool limits to an opened *sql.DB.
func ApplyPoolConfig(conn *sql.DB, cfg PoolConfig) error {
	if conn == nil {
		return errors.New("nil *sql.DB")
	}
	if cfg.MaxOpenConns > 0 {
		conn.SetMaxOpenConns(cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns >= 0 {
		conn.SetMaxIdleConns(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifetime >= 0 {
		conn.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	}
	if cfg.ConnMaxIdleTime >= 0 {
		conn.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	}
	return nil
}

// Open pins the migration connection to one schema even when the DSN lists several.
func Open(dsn, migrationSchema string, cfg PoolConfig) (*sql.DB, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if migrationSchema != "" {
		// Never let search_path expand a placeholder or truncate an identifier.
		if len(migrationSchema) > 63 || strings.ContainsRune(migrationSchema, 0) || migrationSchema == "$user" ||
			strings.HasPrefix(migrationSchema, "pg_") || migrationSchema == "information_schema" {
			return nil, errors.New("invalid migration schema")
		}
		config.RuntimeParams["search_path"] = pgx.Identifier{migrationSchema}.Sanitize()
	}
	conn := stdlib.OpenDB(*config)
	if err := ApplyPoolConfig(conn, cfg); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
