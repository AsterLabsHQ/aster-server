package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RuntimeSchemaError describes a failure that can be corrected before starting Ones.
type RuntimeSchemaError string

const (
	RuntimeMigrationPending             RuntimeSchemaError = "migration_pending"
	RuntimeSchemaMissing                RuntimeSchemaError = "missing"
	RuntimeSchemaBehind                 RuntimeSchemaError = "behind"
	RuntimeSchemaUpgradeRequired        RuntimeSchemaError = "upgrade_required"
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
	if reason == RuntimeMigrationPending {
		return "Inspect the applying index and its origin, then use ones migrate --recover=VERSION. For an existing CREATE remnant, also pass --confirm-index-oid=OID. Never delete the ledger row."
	}
	if reason == RuntimeSchemaUpgradeRequired {
		return "Please upgrade the binary."
	}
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
	return retryRuntimeGrants(ctx, func() (bool, error) {
		return checkRuntimeSnapshot(ctx, db, service, runtimeStatus.checkGrants)
	})
}

// PostgreSQL privilege functions can see newer ACLs than the manifest in our
// repeatable-read snapshot. Release the transaction before waiting for a retry.
func retryRuntimeGrants(ctx context.Context, check func() (bool, error)) error {
	const maxRetries = 3
	for retries := 0; ; retries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		retry, err := check()
		if !retry || retries == maxRetries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func checkRuntimeSnapshot(ctx context.Context, db *sql.DB, service string, checkGrants func(runtimeStatus, string) error) (bool, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var schema sql.NullString
	var role string
	var owner sql.NullBool
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_schema(), CURRENT_USER,
		(SELECT pg_catalog.pg_get_userbyid(c.relowner) = CURRENT_USER
		 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = pg_catalog.current_schema() AND c.relname = 'schema_migrations' AND c.relkind = 'r')`).Scan(&schema, &role, &owner); err != nil {
		return false, err
	}
	if !schema.Valid || !owner.Valid {
		return false, RuntimeSchemaMissing
	}
	if !runtimeRoleAllowed(service, role, owner.Bool) {
		return false, RuntimeSchemaInsufficientPrivileges
	}
	// Resolve only the first effective schema. An unqualified view name could
	// instead resolve to a different Ones installation later in the search path.
	view := pgx.Identifier{schema.String, "runtime_schema_status"}.Sanitize()
	// Select the whole row so an installed B2 view need not have B3 columns.
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT pg_catalog.to_jsonb(runtime_schema_status) FROM `+view).Scan(&raw)
	if err != nil {
		err = runtimeStatusError(err)
		return errors.Is(err, RuntimeSchemaInsufficientPrivileges), err
	}
	var status runtimeStatus
	if planError != nil || json.Unmarshal(raw, &status) != nil {
		return false, RuntimeSchemaBehind
	}
	if err := status.checkSchema(knownMigrations); err != nil {
		return false, err
	}
	if !owner.Bool {
		if err := checkGrants(status, role); err != nil {
			return !errors.Is(err, RuntimeSchemaUpgradeRequired), err
		}
	}
	if !status.PrivilegesReady {
		return true, RuntimeSchemaInsufficientPrivileges
	}
	return false, tx.Commit()
}

func runtimeStatusError(err error) error {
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
	return err
}

func sharedRuntime(role string) bool {
	return role == "aster_runtime" || strings.HasPrefix(role, "ones_rt_")
}

func runtimeRoleAllowed(service, role string, owner bool) bool {
	if owner {
		dedicated := strings.HasPrefix(role, "aster_") && strings.HasSuffix(role, "_runtime")
		return service == "" && !dedicated && !sharedRuntime(role)
	}
	if service == "" {
		return sharedRuntime(role)
	}
	if service == "relay_v2" {
		return role == "aster_relay_v2_runtime"
	}
	prefix := "aster_" + service
	// B3-2a/B3-4a will narrow API and worker logins by process type.
	return role == "aster_runtime" || role == prefix+"_runtime" ||
		role == prefix+"_api_runtime" || role == prefix+"_worker_runtime"
}

// The SQL projection and the binary read the same dollar-quoted JSON map.
func serviceDigests(manifest string) (map[string]string, error) {
	const tag = "$checksums$"
	_, rest, start := strings.Cut(manifest, tag)
	payload, _, end := strings.Cut(rest, tag)
	var checksums map[string]string
	if !start || !end || json.Unmarshal([]byte(payload), &checksums) != nil || len(checksums) == 0 {
		return nil, RuntimeSchemaBehind
	}
	for _, digest := range checksums {
		if digest == "" {
			return nil, RuntimeSchemaBehind
		}
	}
	return checksums, nil
}

func serviceChecksum(manifest, role string) (string, error) {
	checksums, err := serviceDigests(manifest)
	if err != nil {
		return "", err
	}
	if _, registered := checksums[role]; !registered {
		return "", RuntimeSchemaInsufficientPrivileges
	}

	return checksums[role], nil
}
