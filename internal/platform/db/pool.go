// Package db provides database connection pool configuration, transaction and
// savepoint management, retryable transaction execution, PostgreSQL error
// classification, and helpers for scanning already-obtained SQL result sets.
//
// In accordance with the M5 SQL contract, this package intentionally does not
// accept arbitrary SQL strings from callers; domain and query packages execute
// statically inspectable SQL statements directly on *sql.Tx / *sql.DB.
package db

import (
	"database/sql"
	"errors"
	"time"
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

// Open opens a database handle using driverName and dsn and applies pool limits.
func Open(driverName, dsn string, cfg PoolConfig) (*sql.DB, error) {
	conn, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	if err := ApplyPoolConfig(conn, cfg); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
