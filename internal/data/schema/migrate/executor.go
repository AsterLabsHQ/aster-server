package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Apply never retries a durable applying row. The caller's deadline (the
// operator's ONES_MIGRATION_TIMEOUT) bounds acquisition, retries and all DDL.
func (p Plan) Apply(ctx context.Context, db *sql.DB) error {
	return p.run(ctx, db, 0)
}

// Recover repairs only the explicitly named pending index. A separate Apply
// is required for any later migrations.
func (p Plan) Recover(ctx context.Context, db *sql.DB, version int64) error {
	if version <= 0 || version > int64(len(p.steps)) || p.steps[version-1].index == nil {
		return ErrHistory
	}
	return p.run(ctx, db, version)
}

func (p Plan) run(ctx context.Context, db *sql.DB, recovery int64) error {
	if len(p.steps) == 0 {
		return ErrHistory
	}
	if p.steps[0].Name == sharedBaseline && (p.steps[0].Checksum != sharedDigest || len(p.steps) < 2 || p.steps[1].Name != grantState || p.steps[1].index != nil) {
		return ErrHistory
	}
	if p.LockTimeout == 0 {
		p.LockTimeout = 5 * time.Second
	}
	if p.StatementTimeout == 0 {
		p.StatementTimeout = 5 * time.Minute
	}
	if p.LockTimeout < time.Millisecond || p.StatementTimeout < time.Millisecond {
		return errors.New("invalid migration timeout")
	}
	for attempt := 0; ; attempt++ {
		retry, err := p.attempt(ctx, db, recovery)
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

func (p Plan) attempt(ctx context.Context, db *sql.DB, recovery int64) (bool, error) {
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
	if err := timeouts(ctx, conn, milliseconds(p.LockTimeout), milliseconds(p.StatementTimeout)); err != nil {
		return false, err
	}
	if _, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock(49464612282)`); err != nil {
		return recovery == 0, err
	}

	retry, err := p.locked(ctx, conn, recovery)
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

func (p Plan) locked(ctx context.Context, conn *sql.Conn, recovery int64) (bool, error) {
	next, err := p.batch(ctx, conn, recovery)
	if err != nil {
		return recovery == 0, err
	}
	if recovery != 0 {
		return false, complete(ctx, conn, p.steps[next-1], true)
	}
	for next < len(p.steps) {
		s := p.steps[next]
		if err := s.index.preflight(ctx, conn); err != nil {
			return true, err
		}
		// Commit applying (including the Contract floor) before concurrent DDL.
		if err := markApplying(ctx, conn, s); err != nil {
			return true, err
		}
		if err := complete(ctx, conn, s, false); err != nil {
			return false, err
		}
		if next+1 == len(p.steps) {
			break
		}
		next, err = p.batch(ctx, conn, 0)
		if err != nil {
			return true, err
		}
	}
	return false, nil
}

func markApplying(ctx context.Context, conn *sql.Conn, s step) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := record(ctx, tx, s, "applying"); err != nil {
		return err
	}
	return tx.Commit()
}

// Consecutive transactional files share a commit. In particular the B2
// conversion, 0002, initial views and seed hooks cannot be torn apart.
func (p Plan) batch(ctx context.Context, conn *sql.Conn, recovery int64) (int, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	next, err := p.inspect(ctx, tx, recovery)
	if err != nil {
		return 0, err
	}
	if recovery == 0 {
		for next < len(p.steps) && p.steps[next].index == nil {
			s := p.steps[next]
			if err := executeFile(ctx, tx, s); err != nil {
				return 0, fmt.Errorf("%s: %w", s.Name, err)
			}
			if err := record(ctx, tx, s, "applied"); err != nil {
				return 0, err
			}
			next++
		}
		if p.Refresh != nil {
			if err := p.Refresh(ctx, tx); err != nil {
				return 0, err
			}
		}
	}
	return next, tx.Commit()
}

func executeFile(ctx context.Context, tx *sql.Tx, s step) error {
	_, err := tx.ExecContext(ctx, s.sql)
	return err
}
