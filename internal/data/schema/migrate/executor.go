package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Apply serializes inspection, installation, refresh and verification. READ
// COMMITTED gives inspection a fresh snapshot after waiting for another installer.
func (p Plan) Apply(ctx context.Context, db *sql.DB) error {
	if p.sql == "" || p.Refresh == nil {
		return errors.New("missing baseline or refresh hook")
	}
	if p.LockTimeout == 0 {
		p.LockTimeout = 5 * time.Second
	}
	if p.LockTimeout < time.Millisecond || p.StatementTimeout != 0 && p.StatementTimeout < time.Millisecond {
		return errors.New("invalid migration timeout")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lock, statement := p.limits(ctx)
	var major int
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		return err
	}
	if major != 17 {
		return fmt.Errorf("migrations require PostgreSQL 17, got %d", major)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
		fmt.Sprintf("%dms", lock.Milliseconds()), fmt.Sprintf("%dms", statement.Milliseconds())); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(49464612282)`); err != nil {
		return err
	}
	// Do not resolve installation objects in a later schema or a temp table.
	if _, err := tx.ExecContext(ctx, `SELECT pg_catalog.set_config('search_path',
     pg_catalog.quote_ident(pg_catalog.current_schema()) || ', pg_temp', true)`); err != nil {
		return err
	}
	empty, err := inspect(ctx, tx, p.checksum)
	if err != nil {
		return err
	}
	if empty {
		if err := install(ctx, tx, p); err != nil {
			return fmt.Errorf("%s: %w", Name, err)
		}
	}
	if err := p.Refresh(ctx, tx); err != nil {
		return err
	}
	if err := checkInternalACL(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
