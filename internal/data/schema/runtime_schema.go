package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"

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

// CheckRuntimeSchema verifies the installed baseline and its effective grants
// through a status view so the runtime role needs no ledger privileges.
func CheckRuntimeSchema(ctx context.Context, db *sql.DB) error {
	return CheckServiceRuntimeSchema(ctx, db, "")
}

// CheckServiceRuntimeSchema also rejects a different service's credentials.
// The shared account remains available for rolling back a split deployment.
func CheckServiceRuntimeSchema(ctx context.Context, db *sql.DB, service string) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var schema sql.NullString
	var role string
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_schema(), CURRENT_USER`).Scan(&schema, &role); err != nil {
		return err
	}
	if service != "" && role != "aster_runtime" && role != "aster_"+service+"_runtime" {
		return RuntimeSchemaInsufficientPrivileges
	}
	if !schema.Valid {
		return RuntimeSchemaMissing
	}
	// Resolve only the first effective schema. An unqualified view name could
	// instead resolve to a different Ones installation later in the search path.
	view := pgx.Identifier{schema.String, "runtime_schema_status"}.Sanitize()
	// The generator hashes the VALUES payload, excluding its checksum header.
	_, rows, _ := strings.Cut(serviceGrantsSQL, "FROM (VALUES\n")
	grantsChecksum := fmt.Sprintf("%x", sha256.Sum256([]byte(rows)))
	var baselineReady, privilegesReady bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(baseline_checksum = $1 AND grants_checksum = $2, false),
		COALESCE(privileges_ready, false) FROM `+view, baselineChecksum, grantsChecksum).Scan(&baselineReady, &privilegesReady)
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
	if !baselineReady {
		return RuntimeSchemaBehind
	}
	if !privilegesReady {
		return RuntimeSchemaInsufficientPrivileges
	}
	return tx.Commit()
}
