package migrate

import (
	"context"
	"database/sql"
	"errors"
)

var ErrRebuild = errors.New("schema does not match the baseline, the database must be rebuilt")

const ledger = `CREATE TABLE schema_migrations (
    name text PRIMARY KEY,
    checksum text NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT now()
)`

// A missing ledger is sufficient for installation only in an empty schema.
// Check the relation and its shape before referring to any of its columns.
func inspect(ctx context.Context, tx *sql.Tx, checksum string) (bool, error) {
	var empty, valid bool
	err := tx.QueryRowContext(ctx, `WITH app AS (
    SELECT oid FROM pg_catalog.pg_namespace WHERE nspname = current_schema()
 )
 SELECT NOT EXISTS (
     SELECT FROM pg_catalog.pg_depend d WHERE d.refclassid = 'pg_namespace'::regclass
         AND d.refobjid = app.oid AND d.classid <> 'pg_default_acl'::regclass
 ) AND NOT EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace = app.oid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_proc WHERE pronamespace = app.oid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_type WHERE typnamespace = app.oid), EXISTS (
     SELECT FROM pg_catalog.pg_class c
     WHERE c.relnamespace = app.oid AND c.relname = 'schema_migrations' AND c.relkind = 'r'
       AND c.relpersistence = 'p' AND NOT c.relrowsecurity
       AND (SELECT count(*) = 3 AND bool_and(a.attnotnull AND
            a.attgenerated = '' AND a.attidentity = '' AND a.atttypmod = -1 AND
            CASE a.attname WHEN 'name' THEN a.atttypid = 'text'::regtype AND NOT a.atthasdef
                 WHEN 'checksum' THEN a.atttypid = 'text'::regtype AND NOT a.atthasdef
                 WHEN 'applied_at' THEN a.atttypid = 'timestamptz'::regtype AND EXISTS (
                     SELECT FROM pg_catalog.pg_attrdef d WHERE d.adrelid = c.oid AND d.adnum = a.attnum
                       AND pg_catalog.pg_get_expr(d.adbin, d.adrelid) = 'now()')
                 ELSE false END)
            FROM pg_catalog.pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped)
       AND EXISTS (SELECT FROM pg_catalog.pg_constraint k
            JOIN pg_catalog.pg_attribute a ON a.attrelid = k.conrelid AND a.attname = 'name'
            WHERE k.conrelid = c.oid AND k.contype = 'p' AND k.conkey = ARRAY[a.attnum])
 ) FROM app`).Scan(&empty, &valid)
	if err == sql.ErrNoRows {
		return false, ErrRebuild
	}
	if err != nil || empty {
		return empty, err
	}
	if !valid {
		return false, ErrRebuild
	}
	var matches bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = 1 AND count(*) FILTER (
     WHERE name = $1 AND checksum = $2) = 1 FROM schema_migrations`, Name, checksum).Scan(&matches); err != nil {
		return false, err
	}
	if !matches {
		return false, ErrRebuild
	}
	return false, nil
}

func install(ctx context.Context, tx *sql.Tx, p Plan) error {
	if _, err := tx.ExecContext(ctx, ledger); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, p.sql); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`, Name, p.checksum)
	return err
}
