package migrate

import (
	"context"
	"database/sql"
	"fmt"
)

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
