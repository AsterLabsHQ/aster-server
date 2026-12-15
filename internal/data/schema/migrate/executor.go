package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Apply never retries a durable applying row. The caller's deadline (the
// operator's ONES_MIGRATION_TIMEOUT) bounds acquisition, retries and all DDL.
func (p Plan) Apply(ctx context.Context, db *sql.DB) error {
	return p.run(ctx, db, 0, 0)
}

// Recover repairs only the explicitly named pending index. A separate Apply
// is required to finish the chain and publish grants.
func (p Plan) Recover(ctx context.Context, db *sql.DB, version int64) error {
	return p.RecoverWithOID(ctx, db, version, 0)
}

// RecoverWithOID requires the operator to identify an existing CREATE remnant.
// DROP must use the OID already recorded before the first attempt.
func (p Plan) RecoverWithOID(ctx context.Context, db *sql.DB, version int64, confirmed uint32) error {
	if version <= 0 || version > int64(len(p.steps)) || p.steps[version-1].index == nil {
		return ErrHistory
	}
	if p.steps[version-1].index.drop && confirmed != 0 {
		return ErrHistory
	}
	return p.run(ctx, db, version, confirmed)
}

func (p Plan) run(ctx context.Context, db *sql.DB, recovery int64, confirmed uint32) error {
	if len(p.steps) == 0 {
		return ErrHistory
	}
	if p.steps[0].Name == sharedBaseline && (p.steps[0].Checksum != sharedDigest || len(p.steps) < 2 || p.steps[1].Name != grantState || p.steps[1].index != nil) {
		return ErrHistory
	}
	if p.LockTimeout == 0 {
		p.LockTimeout = 5 * time.Second
	}
	if p.LockTimeout < time.Millisecond || p.StatementTimeout != 0 && p.StatementTimeout < time.Millisecond {
		return errors.New("invalid migration timeout")
	}
	for attempt := 0; ; attempt++ {
		retry, err := p.attempt(ctx, db, recovery, confirmed)
		var pg *pgconn.PgError
		if !retry || attempt >= 2 || !errors.As(err, &pg) || pg.Code != "55P03" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(1<<attempt) * 100 * time.Millisecond):
		}
	}
}

func (p Plan) attempt(ctx context.Context, db *sql.DB, recovery int64, confirmed uint32) (bool, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	clean := false
	defer func() {
		if !clean {
			// Also covers a panic, cancellation racing a successful lock, and
			// connection loss during unlock. Never pool a possibly locked session.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()
	var major int
	var lock, statement string
	err = conn.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int / 10000,
        current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&major, &lock, &statement)
	if err != nil {
		return false, err
	}
	if major != 17 {
		return false, fmt.Errorf("migrations require PostgreSQL 17, got %d", major)
	}
	lockLimit, statementLimit := p.limits(ctx)
	if err := timeouts(ctx, conn, milliseconds(lockLimit), milliseconds(statementLimit)); err != nil {
		return false, err
	}
	if _, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock(49464612282)`); err != nil {
		return recovery == 0, err
	}

	retry, err := p.locked(ctx, conn, recovery, confirmed)
	if err != nil {
		return retry, err
	}
	var unlocked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock(49464612282)`).Scan(&unlocked); err != nil {
		return false, err
	}
	if !unlocked {
		return false, errors.New("migration lock lost")
	}
	if err := timeouts(ctx, conn, lock, statement); err != nil {
		return false, err
	}
	clean = true
	return false, nil
}

func milliseconds(d time.Duration) string { return fmt.Sprintf("%dms", d.Milliseconds()) }

func timeouts(ctx context.Context, conn *sql.Conn, lock, statement string) error {
	_, err := conn.ExecContext(ctx, `SELECT set_config('lock_timeout', $1, false), set_config('statement_timeout', $2, false)`, lock, statement)
	return err
}

// A deadline supplied by the operator replaces the fallback statement limit.
// The context also bounds all later statements and retries together.
func (p Plan) limits(ctx context.Context) (time.Duration, time.Duration) {
	statement := p.StatementTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := max(time.Millisecond, time.Until(deadline))
		if statement == 0 || statement > remaining {
			statement = remaining
		}
	} else if statement == 0 {
		statement = 5 * time.Minute
	}
	// PostgreSQL stores both session limits as signed 32-bit milliseconds.
	// Keep the caller's full deadline across statements and retries.
	statement = min(statement, math.MaxInt32*time.Millisecond)
	return min(p.LockTimeout, statement), statement
}

func (p Plan) locked(ctx context.Context, conn *sql.Conn, recovery int64, confirmed uint32) (bool, error) {
	next, refreshed, err := p.start(ctx, conn, recovery)
	if err != nil {
		return recovery == 0, err
	}
	if recovery != 0 {
		s := p.steps[next-1]
		var target uint32
		if s.index.drop {
			if err := conn.QueryRowContext(ctx, `SELECT target_oid::bigint FROM schema_migrations
				WHERE version = $1 AND state = 'applying' AND target_oid IS NOT NULL`, recovery).Scan(&target); err != nil {
				return false, fmt.Errorf("%w: missing DROP identity: %w", ErrHistory, err)
			}
		}
		return false, p.complete(ctx, conn, s, target, confirmed)
	}
	for _, s := range p.steps[next:] {
		if s.index == nil {
			if err := p.transaction(ctx, conn, func(ctx context.Context, tx *sql.Tx) error {
				return applyFile(ctx, tx, s)
			}); err != nil {
				return true, err
			}
			continue
		}
		target, err := s.index.preflight(ctx, conn)
		if err != nil {
			return true, err
		}
		if err := p.transaction(ctx, conn, func(ctx context.Context, tx *sql.Tx) error {
			return record(ctx, tx, s, "applying", target)
		}); err != nil {
			return true, err
		}
		if err := p.complete(ctx, conn, s, target, 0); err != nil {
			return false, err
		}
	}
	if !refreshed && p.Refresh != nil {
		return true, p.transaction(ctx, conn, p.Refresh)
	}
	return false, nil
}

func (p Plan) transaction(ctx context.Context, conn *sql.Conn, run func(context.Context, *sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(ctx, tx); err != nil {
		return err
	}
	if p.steps[0].Name == sharedBaseline {
		if err := checkInternalACL(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Only bootstrap can group files. A retained B2 ledger must become versioned
// together with 0002 so no old writer can mistake it for its single-row ledger.
func (p Plan) start(ctx context.Context, conn *sql.Conn, recovery int64) (int, bool, error) {
	var next int
	var refreshed bool
	err := p.transaction(ctx, conn, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		next, err = p.inspect(ctx, tx, recovery)
		if err != nil {
			return err
		}
		end := 1
		if p.steps[0].Name == sharedBaseline {
			end = 2
		}
		if next >= end {
			return nil
		}
		retained := next == 1
		for next < end {
			if err := applyFile(ctx, tx, p.steps[next]); err != nil {
				return err
			}
			next++
		}
		if retained {
			if err := checkBackfill(ctx, tx); err != nil {
				return err
			}
		}
		if next == len(p.steps) {
			refreshed = true
			if p.Refresh != nil {
				return p.Refresh(ctx, tx)
			}
		} else if p.Initialize != nil {
			if err := p.Initialize(ctx, tx); err != nil {
				return err
			}
			// The next Apply must be able to resume this committed prefix.
			if p.Check != nil {
				return p.Check(ctx, tx)
			}
		}
		return nil
	})
	return next, refreshed, err
}

func applyFile(ctx context.Context, tx *sql.Tx, s step) error {
	if err := executeFile(ctx, tx, s); err != nil {
		return fmt.Errorf("%s: %w", s.Name, err)
	}
	return record(ctx, tx, s, "applied", 0)
}

func executeFile(ctx context.Context, tx *sql.Tx, s step) error {
	_, err := tx.ExecContext(ctx, s.sql)
	return err
}
