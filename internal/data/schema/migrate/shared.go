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

// Freeze #111 independently of the current release. Recompute grantChecksum
// in byte order for both the old view (including unprovisioned services) and
// the rows copied by 0002. Shared logins declared the baseline checksum, not
// the digest of their implicit object list.
func checkBackfill(ctx context.Context, tx *sql.Tx) error {
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH services(role_name, objects, digest) AS (VALUES
		('aster_identity_runtime', 117, '316b69fe56a179c05b10c0f4d6386c8cf7d789a9a228e3a3a43b959a214e7a08'),
		('aster_insights_runtime', 118, '08a46ad6f19d726b2513bf40d2d285173e38027fec39c7cf4bb7236b95f02ea9'),
		('aster_planning_runtime', 156, 'c21126a33fe6155dc94e2370ece444b78f93243966c5acf01ecaa63f55100849'),
		('aster_project_runtime', 192, 'c39934719ab3a8d24b57d4c6d72efac6b9fa47c1d3650368b3f9c75d34a27372'),
		('aster_workitem_runtime', 162, '8d52b7cd4eccab0c50d9d652016eb7462e5120a7aac08e0ab909075253c7dfc4')
	), expected(active, role_name, objects, digest, declared) AS (
		SELECT false, role_name, objects, digest, digest FROM services
		UNION ALL
		SELECT true, r.rolname::text, coalesce(s.objects, 278),
		       coalesce(s.digest, '10c658007dd28981890f78e06126815e403660eff88833ad27ee923e4dd3abd8'),
		       coalesce(s.digest, $1::text)
		FROM pg_roles r LEFT JOIN services s ON s.role_name = r.rolname::text
		WHERE (s.role_name IS NOT NULL OR r.rolname = 'aster_runtime' OR starts_with(r.rolname, 'ones_rt_'))
		  AND has_table_privilege(r.oid, 'runtime_schema_status'::regclass, 'SELECT')
	), entries(active, role_name, object_name, permissions, lock_column, declared) AS (
		SELECT false, role_name, object_name, permissions, lock_column, grants_checksum
		FROM runtime_service_grants
		UNION ALL
		SELECT true, role_name, object_name, permissions, lock_column, role_grants_checksum
		FROM runtime_active_grants
	), actual AS (
		SELECT active, role_name, count(*) AS objects, min(declared) AS declared,
		       encode(sha256(string_agg(
		           convert_to(object_name, 'UTF8') || '\x00'::bytea ||
		           convert_to(permissions, 'UTF8') || '\x00'::bytea ||
		           coalesce(convert_to(lock_column, 'UTF8') || '\x00'::bytea, ''::bytea),
		           ''::bytea ORDER BY object_name COLLATE "C")), 'hex') AS digest,
		       count(*) = count(DISTINCT object_name) AND count(*) = count(permissions)
		           AND count(*) = count(declared) AND min(declared) = max(declared) AS valid
		FROM entries GROUP BY active, role_name
	)
	SELECT EXISTS (SELECT FROM runtime_active_grants)
	AND NOT EXISTS (
		SELECT FROM expected e FULL JOIN actual a USING (active, role_name)
		WHERE a.valid IS NOT TRUE OR e.objects IS DISTINCT FROM a.objects
		   OR e.digest IS DISTINCT FROM a.digest OR e.declared IS DISTINCT FROM a.declared
	)`, sharedDigest).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return fmt.Errorf("%w: incomplete B2 grant backfill", ErrHistory)
	}
	return nil
}

// PUBLIC (ACL grantee OID 0) must be checked even before the first runtime
// login exists. Column-only rights do not show up in has_table_privilege.
func checkInternalACL(ctx context.Context, tx *sql.Tx) error {
	var role, table string
	err := tx.QueryRowContext(ctx, `WITH internal_tables AS (
		SELECT oid, relname, relacl FROM pg_catalog.pg_class
		WHERE oid IN ('schema_migrations'::regclass, 'runtime_active_grants'::regclass)
	)
		SELECT 'PUBLIC'::name AS rolname, c.relname
		FROM internal_tables c
		WHERE EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) WHERE grantee = 0)
		   OR EXISTS (SELECT FROM pg_catalog.pg_attribute a
		              CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) acl
		              WHERE a.attrelid = c.oid AND NOT a.attisdropped AND acl.grantee = 0)
		UNION ALL
		SELECT r.rolname, c.relname
		FROM pg_catalog.pg_roles r CROSS JOIN internal_tables c
		WHERE (r.rolname ~ '^aster(_[a-z0-9_]+)?_runtime$' OR starts_with(r.rolname, 'ones_rt_')
		       OR EXISTS (SELECT FROM runtime_active_grants a WHERE a.role_name = r.rolname::text)
		       OR EXISTS (SELECT FROM runtime_service_grants_desired d WHERE d.role_name = r.rolname::text))
		  AND (has_table_privilege(r.oid, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
		       OR has_any_column_privilege(r.oid, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))
		ORDER BY rolname
		LIMIT 1`).Scan(&role, &table)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("runtime role %s has privileges on internal table %s", role, table)
}
