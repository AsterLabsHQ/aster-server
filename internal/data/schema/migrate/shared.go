package migrate

import (
	"context"
	"database/sql"
	"fmt"
)

// Only the owner may hold direct grants, even before any runtime login
// exists. Also check effective rights for registered and provisioned logins.
func checkInternalACL(ctx context.Context, tx *sql.Tx) error {
	var role, table string
	err := tx.QueryRowContext(ctx, `WITH internal_tables AS (
		SELECT oid, relname, relowner, relacl FROM pg_catalog.pg_class
		WHERE oid IN ('schema_migrations'::regclass, 'runtime_grant_checksums'::regclass)
	)
		SELECT CASE WHEN acl.grantee = 0 THEN 'PUBLIC'::name ELSE pg_get_userbyid(acl.grantee) END AS rolname, c.relname
		FROM internal_tables c
		CROSS JOIN LATERAL (
			SELECT grantee FROM pg_catalog.aclexplode(c.relacl)
			UNION ALL
			SELECT grantee FROM pg_catalog.pg_attribute a
			CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl)
			WHERE a.attrelid = c.oid AND NOT a.attisdropped
		) acl
		WHERE acl.grantee <> c.relowner
		UNION ALL
		SELECT r.rolname, c.relname
		FROM pg_catalog.pg_roles r CROSS JOIN internal_tables c
		WHERE (EXISTS (SELECT FROM runtime_grant_checksums a WHERE a.role_name = r.rolname::text)
		       OR EXISTS (SELECT FROM runtime_service_grants d WHERE d.role_name = r.rolname::text))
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
