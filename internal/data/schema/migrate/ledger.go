package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrPending = errors.New("pending index migration")
var ErrHistory = errors.New("incompatible migration history")

const (
	sharedBaseline = "0001_baseline.sql"
	// #111, c5c738fccf6bcedc780a2833bdc63b17de97b71b, including records.runtime_lock.
	sharedDigest = "f44273ef255ec9ae2519d64a2f817d42d36b14689dc618f1195fb148c12431ef"
	grantState   = "0002_runtime_grant_state.sql"
)

const ledger = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version bigint PRIMARY KEY CHECK (version > 0),
    name text NOT NULL UNIQUE CHECK (name ~ '^[0-9]{4}_[a-z0-9_]+\.sql$'),
    checksum text NOT NULL,
    min_compatible_version bigint NOT NULL DEFAULT 0 CHECK (min_compatible_version >= 0 AND min_compatible_version <= version),
    state text NOT NULL DEFAULT 'applied' CHECK (state IN ('applying', 'applied')),
    target_oid oid,
    applied_at timestamptz NOT NULL DEFAULT now()
)`

// Keep the relation OID, applied_at and dependent B2 views. No intermediate
// one-row versioned ledger may become visible to a B2 migrator.
const upgrade = `ALTER TABLE schema_migrations
    DROP CONSTRAINT schema_migrations_pkey;
ALTER TABLE schema_migrations
    ADD COLUMN version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD PRIMARY KEY (version),
    ADD UNIQUE (name),
    ADD CHECK (name ~ '^[0-9]{4}_[a-z0-9_]+\.sql$'),
    ADD COLUMN min_compatible_version bigint NOT NULL DEFAULT 0 CHECK (min_compatible_version >= 0 AND min_compatible_version <= version),
    ADD COLUMN state text NOT NULL DEFAULT 'applied' CHECK (state IN ('applying', 'applied')),
    ADD COLUMN target_oid oid;
ALTER TABLE schema_migrations ALTER COLUMN version DROP DEFAULT`

func (p Plan) inspect(ctx context.Context, tx *sql.Tx, recovery int64) (int, error) {
	var exists, versioned bool
	err := tx.QueryRowContext(ctx, `SELECT true, EXISTS (
        SELECT FROM pg_catalog.pg_attribute a
        WHERE a.attrelid = c.oid AND a.attname = 'version' AND NOT a.attisdropped)
        FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = current_schema() AND c.relname = 'schema_migrations' AND c.relkind = 'r'`).Scan(&exists, &versioned)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if !exists {
		if recovery != 0 {
			return 0, ErrHistory
		}
		_, err = tx.ExecContext(ctx, ledger)
		return 0, err
	}
	if !versioned {
		if recovery != 0 || p.steps[0].Name != sharedBaseline {
			return 0, ErrHistory
		}
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT count(*) = 1 AND count(*) FILTER (WHERE name = $1 AND checksum = $2) = 1
            FROM schema_migrations`, sharedBaseline, sharedDigest).Scan(&valid); err != nil {
			return 0, err
		}
		if !valid {
			return 0, ErrHistory
		}
		if err := checkB2Views(ctx, tx); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, upgrade)
		return 1, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT version, name, checksum, min_compatible_version, state FROM schema_migrations ORDER BY version`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var installed Entry
		var state string
		if err := rows.Scan(&installed.Version, &installed.Name, &installed.Checksum, &installed.Minimum, &state); err != nil {
			return 0, err
		}
		if count >= len(p.steps) || p.steps[count].Entry != installed {
			return 0, fmt.Errorf("%w at version %d", ErrHistory, installed.Version)
		}
		if state == "applying" && recovery == 0 {
			if p.steps[count].index == nil {
				return 0, ErrHistory
			}
			return 0, fmt.Errorf("%w: %s is applying, explicit recovery required", ErrPending, installed.Name)
		}
		if installed.Version == recovery {
			if state != "applying" || p.steps[count].index == nil {
				return 0, ErrHistory
			}
		} else if state != "applied" {
			return 0, ErrHistory
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if count == 0 || (p.steps[0].Name == sharedBaseline && count < 2) || (recovery != 0 && int64(count) != recovery) {
		return 0, ErrHistory
	}
	if p.Check != nil {
		if err := p.Check(ctx, tx); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func record(ctx context.Context, db *sql.Tx, s step, state string, target uint32) error {
	_, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum, min_compatible_version, state, target_oid)
        VALUES ($1, $2, $3, $4, $5, nullif($6::bigint, 0)::oid)`, s.Version, s.Name, s.Checksum, s.Minimum, state, int64(target))
	return err
}

func (p Plan) complete(ctx context.Context, conn *sql.Conn, s step, target, confirmed uint32) error {
	if err := s.index.finish(ctx, conn, target, confirmed); err != nil {
		return fmt.Errorf("%w: %s remains applying: %w", ErrPending, s.Name, err)
	}
	return p.transaction(ctx, conn, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET state = 'applied', applied_at = now()
			WHERE version = $1 AND name = $2 AND checksum = $3 AND min_compatible_version = $4 AND state = 'applying'
			  AND target_oid IS NOT DISTINCT FROM nullif($5::bigint, 0)::oid`, s.Version, s.Name, s.Checksum, s.Minimum, int64(target))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrHistory
		}
		return nil
	})
}
