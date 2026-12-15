package migrate

import (
	"context"
	"database/sql"
	"fmt"
)

// A retained #111 database must have the complete local projection. An
// identically named object later on search_path cannot supply a missing view.
func checkB2Views(ctx context.Context, tx *sql.Tx) error {
	var complete bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = 4 FROM pg_catalog.pg_class
		WHERE relnamespace = current_schema()::regnamespace AND relkind = 'v'
		AND pg_catalog.pg_get_userbyid(relowner) = current_user
		AND relname IN ('runtime_table_write_policy', 'runtime_service_grants',
		                'runtime_object_privileges', 'runtime_schema_status')`).Scan(&complete); err != nil {
		return err
	}
	if !complete {
		return fmt.Errorf("%w: incomplete B2 grant views", ErrHistory)
	}
	return nil
}

// Check the frozen B2 manifest even for roles that were never provisioned.
// Only logins that could read this schema's status view need active rows.
func checkBackfill(ctx context.Context, tx *sql.Tx) error {
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH expected(role_name, objects) AS (VALUES
		('aster_identity_runtime', 117), ('aster_insights_runtime', 118),
		('aster_planning_runtime', 156), ('aster_project_runtime', 192),
		('aster_workitem_runtime', 162)
	), provisioned AS (
		SELECT r.rolname::text AS role_name, coalesce(e.objects, 278) AS objects
		FROM pg_roles r LEFT JOIN expected e ON e.role_name = r.rolname::text
		WHERE (e.role_name IS NOT NULL OR r.rolname = 'aster_runtime' OR starts_with(r.rolname, 'ones_rt_'))
		  AND has_table_privilege(r.oid, 'runtime_schema_status'::regclass, 'SELECT')
	)
	SELECT EXISTS (SELECT FROM runtime_active_grants)
	AND NOT EXISTS (SELECT FROM expected e WHERE e.objects <> (
		SELECT count(DISTINCT object_name) FROM runtime_service_grants g WHERE g.role_name = e.role_name))
	AND NOT EXISTS (SELECT FROM provisioned p WHERE p.objects <> (
		SELECT count(*) FROM runtime_active_grants a WHERE a.role_name = p.role_name))`).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return fmt.Errorf("%w: incomplete B2 grant backfill", ErrHistory)
	}
	return nil
}

// Include unprovisioned logins and effective grants through PUBLIC or role
// membership. Column-only rights do not show up in has_table_privilege.
func checkInternalACL(ctx context.Context, tx *sql.Tx) error {
	var role, table string
	err := tx.QueryRowContext(ctx, `SELECT r.rolname, c.relname
		FROM pg_catalog.pg_roles r CROSS JOIN pg_catalog.pg_class c
		WHERE c.oid IN ('schema_migrations'::regclass, 'runtime_active_grants'::regclass)
		  AND (r.rolname ~ '^aster(_[a-z0-9_]+)?_runtime$' OR starts_with(r.rolname, 'ones_rt_')
		       OR EXISTS (SELECT FROM runtime_active_grants a WHERE a.role_name = r.rolname::text)
		       OR EXISTS (SELECT FROM runtime_service_grants_desired d WHERE d.role_name = r.rolname::text))
		  AND (has_table_privilege(r.oid, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
		       OR has_any_column_privilege(r.oid, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))
		LIMIT 1`).Scan(&role, &table)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("runtime role %s has privileges on internal table %s", role, table)
}
