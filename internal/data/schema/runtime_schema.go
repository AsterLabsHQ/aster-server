package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

func (reason RuntimeSchemaError) Error() string {
	message := "runtime schema not ready: " + string(reason)
	if hint := reason.StartupHint(); hint != "" {
		return message + ". " + hint
	}
	return message
}

// StartupHint contains only static operator guidance safe for process logs.
func (reason RuntimeSchemaError) StartupHint() string {
	if reason == RuntimeSchemaBehind {
		return "If the baseline checksum differs, rebuild the database. For the same baseline, rerun migrate and provision."
	}
	return ""
}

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
	var owner sql.NullBool
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_schema(), CURRENT_USER,
		(SELECT pg_catalog.pg_get_userbyid(c.relowner) = CURRENT_USER
		 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = pg_catalog.current_schema() AND c.relname = 'schema_migrations' AND c.relkind = 'r')`).Scan(&schema, &role, &owner); err != nil {
		return err
	}
	dedicated := role != "aster_runtime" && strings.HasPrefix(role, "aster_") && strings.HasSuffix(role, "_runtime")
	if service == "" && dedicated || service != "" && role != "aster_runtime" && role != "aster_"+service+"_runtime" {
		return RuntimeSchemaInsufficientPrivileges
	}
	if !schema.Valid || !owner.Valid {
		return RuntimeSchemaMissing
	}
	if service == "" && role != "aster_runtime" && !strings.HasPrefix(role, "ones_rt_") && !owner.Bool {
		return RuntimeSchemaInsufficientPrivileges
	}
	// Resolve only the first effective schema. An unqualified view name could
	// instead resolve to a different Ones installation later in the search path.
	view := pgx.Identifier{schema.String, "runtime_schema_status"}.Sanitize()
	var baselineReady, privilegesReady bool
	if !dedicated {
		// Shared logins and the migration owner use the baseline and the
		// full effective ACL check, including on pre-split databases.
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(baseline_checksum = $1, false),
			COALESCE(privileges_ready, false) FROM `+view, baselineChecksum).Scan(&baselineReady, &privilegesReady)
	} else {
		checksum, errChecksum := serviceChecksum(serviceGrantsSQL, role)
		if errChecksum != nil {
			return errChecksum
		}
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(baseline_checksum = $1 AND role_grants_checksum = $2, false),
			COALESCE(privileges_ready, false) FROM `+view, baselineChecksum, checksum).Scan(&baselineReady, &privilegesReady)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeSchemaMissing
	}
	var postgres *pgconn.PgError
	if errors.As(err, &postgres) {
		switch postgres.Code {
		case "42703":
			return RuntimeSchemaBehind
		case "42P01", "3F000":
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

// The SQL projection and the binary read the same dollar-quoted JSON map.
func serviceChecksum(manifest, role string) (string, error) {
	const tag = "$checksums$"
	_, rest, start := strings.Cut(manifest, tag)
	payload, _, end := strings.Cut(rest, tag)
	var checksums map[string]string
	if !start || !end || json.Unmarshal([]byte(payload), &checksums) != nil {
		return "", RuntimeSchemaBehind
	}
	if _, registered := checksums[role]; !registered {
		return "", RuntimeSchemaInsufficientPrivileges
	}
	if checksums[role] == "" {
		return "", RuntimeSchemaBehind
	}
	return checksums[role], nil
}
