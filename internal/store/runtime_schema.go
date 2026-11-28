package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RuntimeSchemaError describes a failure that can be corrected before starting Ones.
type RuntimeSchemaError string

const (
	RuntimeSchemaMissing                RuntimeSchemaError = "missing"
	RuntimeSchemaBehind                 RuntimeSchemaError = "behind"
	RuntimeSchemaInsufficientPrivileges RuntimeSchemaError = "insufficient_privileges"
)

func (reason RuntimeSchemaError) Error() string { return "runtime schema not ready: " + string(reason) }

// CheckRuntimeSchema verifies a migrated schema and its required effective grants
// without reading the private migration ledger as the runtime role.
func CheckRuntimeSchema(ctx context.Context, db *sql.DB) error {
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migration names: %w", err)
	}
	required := make([]string, len(entries))
	for i, entry := range entries {
		required[i] = entry.Name()
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var schema sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_schema()`).Scan(&schema); err != nil {
		return err
	}
	if !schema.Valid {
		return RuntimeSchemaMissing
	}
	// Resolve only the first effective schema. An unqualified view name could
	// instead resolve to a different Ones installation later in the search path.
	view := pgx.Identifier{schema.String, "runtime_schema_status"}.Sanitize()
	var migrated, privilegesReady bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE($1::text[] <@ migrations, false), COALESCE(privileges_ready, false)
		FROM `+view, required).Scan(&migrated, &privilegesReady)
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeSchemaMissing
	}
	var postgres *pgconn.PgError
	if errors.As(err, &postgres) {
		switch postgres.Code {
		case "42P01", "42703", "3F000":
			return RuntimeSchemaMissing
		case "42501":
			return RuntimeSchemaInsufficientPrivileges
		}
	}
	if err != nil {
		return err
	}
	if !migrated {
		return RuntimeSchemaBehind
	}
	if !privilegesReady {
		return RuntimeSchemaInsufficientPrivileges
	}
	return tx.Commit()
}
